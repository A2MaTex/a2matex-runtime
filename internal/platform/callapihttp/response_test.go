package callapihttp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptrace"
	"net/netip"
	"net/textproto"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/A2MaTex/a2matex-runtime/internal/execution/callapi"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
	xerror "github.com/A2MaTex/a2matex-runtime/pkg/x-error"
)

func TestResponseJSONCaptureBoundsAndExtraction(t *testing.T) {
	const config = `{"method":"GET","origin":"https://api.example.com","query":[],"headers":[],"authorization":{"type":"NONE"},"body":{"type":"NONE"},"responseMode":"RETURN_STATUS","responseFields":[{"name":"accessToken","pointer":"/data/accessToken","type":"string","required":true}]}`
	c, issues := callapi.Decode(t.Context(), []byte(config))
	if len(issues) != 0 {
		t.Fatal(issues)
	}
	body := `{"padding":"` + strings.Repeat("x", 3000) + `","data":{"accessToken":"private-token-📷"}}`
	for _, size := range []int{len(body), constants.CallAPIMaxResponseJSONBytes, constants.CallAPIMaxResponseJSONBytes + 1} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			payload := body + strings.Repeat(" ", size-len(body))
			r := receiver(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(404); _, _ = io.WriteString(w, payload) })
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			req, _ := http.NewRequest(http.MethodGet, testOrigin+"/login", nil)
			result, err := r.client.Do(ctx, Request{Origin: testOrigin, HTTP: req, ReadResponseJSON: true})
			if size > constants.CallAPIMaxResponseJSONBytes {
				requireCode(t, err, constants.HTTPResponseExtractionFailed)
				if result.ResponseJSON != nil || result.ResponseText != "" {
					t.Fatal("failed read retained response")
				}
				return
			}
			if err != nil || result.StatusCode != 404 || !result.RequestComplete || !result.ResponseTruncated || strings.Contains(result.ResponseText, "private-token") || len(result.ResponseText) > constants.CallAPIMaxResponseTextBytes {
				t.Fatal(result.StatusCode, err)
			}
			values, err := c.ExtractResponse(ctx, result.ResponseJSON)
			if err != nil || string(values["accessToken"]) != `"private-token-📷"` {
				t.Fatal(values, err)
			}
			if r.seen.Load() != 1 {
				t.Fatal("request replayed")
			}
		})
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if raw, err := readResponseJSON(ctx, strings.NewReader(body)); raw != nil || !errors.Is(err, context.Canceled) {
		t.Fatal("cancelled JSON read", err)
	}
	if raw, err := readResponseJSON(t.Context(), errorReader{}); raw != nil || err == nil {
		t.Fatal("failed JSON read accepted")
	}
}

func TestIOAndOutcomes(t *testing.T) {
	t.Run("UTF8 prefix empty exact limit replacement and bounded read-ahead", func(t *testing.T) {
		for _, tc := range []struct {
			name, body, want string
			truncated        bool
		}{
			{"empty", "", "", false},
			{"exact", strings.Repeat("a", 2048), strings.Repeat("a", 2048), false},
			{"long", strings.Repeat("a", 10000), strings.Repeat("a", 2048), true},
			{"unicode", strings.Repeat("a", 2047) + "📷tail", strings.Repeat("a", 2047), true},
			{"invalid", "a\xffb", "a�b", false},
			{"replacement expansion", strings.Repeat("a", 2046) + "\xff", strings.Repeat("a", 2046), true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				source := &countedReader{reader: strings.NewReader(tc.body)}
				got, truncated, err := readPrefix(source)
				if err != nil || got != tc.want || truncated != tc.truncated || !utf8.ValidString(got) {
					t.Fatalf("size=%d truncated=%v %v", len(got), truncated, err)
				}
				if source.bytes > constants.CallAPIMaxResponseTextBytes+constants.CallAPIResponseBufferBytes {
					t.Fatal("unbounded response read")
				}
			})
		}
		_, _, err := readPrefix(errorReader{})
		if err == nil {
			t.Fatal("body read failure lost")
		}
	})
	t.Run("strict prepared envelope rejected before IO", func(t *testing.T) {
		mutations := []struct {
			name   string
			change func(*http.Request)
		}{
			{"method", func(r *http.Request) { r.Method = "CONNECT" }},
			{"origin", func(r *http.Request) { r.URL.Host = "other.example.com" }},
			{"host", func(r *http.Request) { r.Host = "other.example.com" }},
			{"cookie", func(r *http.Request) { r.Header.Set("Cookie", "secret") }},
			{"proxy", func(r *http.Request) { r.Header.Set("Proxy-Authorization", "secret") }},
			{"framing", func(r *http.Request) { r.Header.Set("Content-Length", "1") }},
			{"trailer", func(r *http.Request) { r.Trailer = http.Header{"X-Secret": {"secret"}} }},
			{"path", func(r *http.Request) { r.URL.Path = "//secret" }},
			{"raw path", func(r *http.Request) { r.URL.RawPath = "/different" }},
			{"unknown length", func(r *http.Request) { r.ContentLength = -1 }},
			{"oversized body", func(r *http.Request) { r.ContentLength = constants.CallAPIMaxWireBodyBytes + 1 }},
			{"oversized URL", func(r *http.Request) { r.URL.Path = "/" + strings.Repeat("a", constants.CallAPIMaxURLBytes) }},
			{"oversized headers", func(r *http.Request) { r.Header.Set("X-Test", strings.Repeat("a", constants.CallAPIMaxHeaderBytes)) }},
			{"header injection", func(r *http.Request) { r.Header.Set("X-Test", "secret\r\nCookie: secret") }},
			{"header name", func(r *http.Request) { r.Header["X Test"] = []string{"secret"} }},
			{"duplicate casing", func(r *http.Request) { r.Header["X-Test"] = []string{"a"}; r.Header["x-test"] = []string{"b"} }},
			{"GET body", func(r *http.Request) { r.Method = "GET" }},
		}
		for _, tc := range mutations {
			t.Run(tc.name, func(t *testing.T) {
				c := New()
				defer c.Close()
				var ioStarted bool
				c.resolve = func(context.Context, string, string) ([]netip.Addr, error) {
					ioStarted = true
					return nil, errors.New("unexpected")
				}
				body := &observedBody{Reader: strings.NewReader("secret")}
				r, _ := http.NewRequest("POST", testOrigin+"/", body)
				r.ContentLength = 6
				tc.change(r)
				ctx, cancel := context.WithTimeout(t.Context(), time.Second)
				defer cancel()
				_, err := c.Do(ctx, Request{Origin: testOrigin, HTTP: r})
				requireCode(t, err, constants.CommandInputUnsupported)
				if ioStarted || body.reads != 0 || !body.closed {
					t.Fatal("preflight performed IO")
				}
			})
		}
		c := New()
		defer c.Close()
		r, _ := http.NewRequest("GET", testOrigin+"/", nil)
		if _, err := c.Do(t.Context(), Request{Origin: testOrigin, HTTP: r}); !errors.Is(err, xerror.ErrCallAPIConfiguration) {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{Got1xxResponse: func(int, textproto.MIMEHeader) error { return nil }})
		if _, err := c.Do(ctx, Request{Origin: testOrigin, HTTP: r}); !errors.Is(err, xerror.ErrCallAPIConfiguration) {
			t.Fatal("inherited trace accepted")
		}
	})
	t.Run("exact request and response envelope boundaries", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		for _, extra := range []int{0, 1} {
			r, _ := http.NewRequest("GET", testOrigin+"/"+strings.Repeat("x", constants.CallAPIMaxURLBytes-len(testOrigin)-1+extra), nil)
			_, err := prepare(ctx, Request{Origin: testOrigin, HTTP: r})
			if (err == nil) != (extra == 0) {
				t.Fatalf("URL boundary extra=%d: %v", extra, err)
			}
			r, _ = http.NewRequest("GET", testOrigin+"/", nil)
			base := len("Host: api.example.com\r\nConnection: close\r\nAccept-Encoding: identity\r\nX-Bound: \r\n\r\n")
			r.Header.Set("X-Bound", strings.Repeat("x", constants.CallAPIMaxHeaderBytes-base+extra))
			_, err = prepare(ctx, Request{Origin: testOrigin, HTTP: r})
			if (err == nil) != (extra == 0) {
				t.Fatalf("header boundary extra=%d: %v", extra, err)
			}
			r, _ = http.NewRequest("POST", testOrigin+"/", strings.NewReader("x"))
			r.ContentLength = int64(constants.CallAPIMaxWireBodyBytes + extra)
			_, err = prepare(ctx, Request{Origin: testOrigin, HTTP: r})
			if (err == nil) != (extra == 0) {
				t.Fatalf("body boundary extra=%d: %v", extra, err)
			}
			f := receiver(t, func(w http.ResponseWriter, _ *http.Request) {
				conn, rw, err := w.(http.Hijacker).Hijack()
				if err != nil {
					return
				}
				defer conn.Close()
				prefix, suffix := "HTTP/1.1 200 OK\r\nX-Bound: ", "\r\nContent-Length: 0\r\n\r\n"
				_, _ = io.WriteString(rw, prefix+strings.Repeat("x", constants.CallAPIMaxHeaderBytes-len(prefix)-len(suffix)+extra)+suffix)
				_ = rw.Flush()
			})
			result, err := send(t, f.client, "GET", testOrigin+"/", nil, nil)
			if extra == 0 {
				if err != nil || result.StatusCode != 200 {
					t.Fatalf("exact response: %+v %v", result, err)
				}
			} else {
				requireCode(t, err, constants.HTTPOutcomeUnknown)
			}
		}
	})
	t.Run("statuses head bodies and informational-header budget", func(t *testing.T) {
		for _, mode := range []string{"success", "head", "gzip", "upgrade", "small-interim", "large-interim", "large-headers", "broken-body"} {
			f := receiver(t, func(w http.ResponseWriter, r *http.Request) {
				switch mode {
				case "gzip":
					w.Header().Set("Content-Encoding", "gzip")
				case "upgrade":
					w.WriteHeader(101)
					return
				case "small-interim":
					for range 12 {
						w.WriteHeader(103)
					}
				case "large-interim":
					w.Header().Set("X-Interim", strings.Repeat("s", 1024))
					for range 20 {
						w.WriteHeader(103)
					}
					w.Header().Del("X-Interim")
				case "large-headers":
					w.Header().Set("X-Large", strings.Repeat("s", constants.CallAPIMaxHeaderBytes))
				case "broken-body":
					w.Header().Set("Content-Length", "100")
				}
				w.WriteHeader(200)
				_, _ = io.WriteString(w, "tiếng 📷")
			})
			method := "GET"
			if mode == "head" {
				method = "HEAD"
			}
			result, err := send(t, f.client, method, testOrigin+"/", nil, nil)
			switch mode {
			case "success", "small-interim":
				if err != nil || result.ResponseText != "tiếng 📷" || !result.RequestComplete {
					t.Fatalf("%s: %+v %v", mode, result, err)
				}
			case "head":
				if err != nil || result.ResponseText != "" || result.ResponseTruncated {
					t.Fatalf("%+v %v", result, err)
				}
			case "gzip", "upgrade":
				requireCode(t, err, constants.HTTPResponseUnsupported)
				if mode == "upgrade" && result.StatusCode != 0 {
					t.Fatal("upgrade invented valid status")
				}
			case "large-interim", "large-headers":
				requireCode(t, err, constants.HTTPOutcomeUnknown)
				if result.StatusCode != 0 || result.RemoteOutcome != constants.CallAPIRemoteUnknown {
					t.Fatal(result)
				}
			case "broken-body":
				requireCode(t, err, constants.HTTPTransportFailed)
				if result.StatusCode != 200 || result.RemoteOutcome != constants.CallAPIRemoteResponseReceived || result.ResponseText != "" {
					t.Fatal(result)
				}
			}
		}
	})
	t.Run("streaming mismatch bounded extra byte and early 2xx", func(t *testing.T) {
		for _, mode := range []string{"short", "long", "early"} {
			release := make(chan struct{})
			f := receiver(t, func(w http.ResponseWriter, r *http.Request) {
				if mode == "early" {
					conn, rw, err := w.(http.Hijacker).Hijack()
					if err != nil {
						return
					}
					_, _ = fmt.Fprint(rw, "HTTP/1.1 200 OK\r\nContent-Length: 0\r\n\r\n")
					_ = rw.Flush()
					<-release
					_ = conn.Close()
					return
				}
				_, _ = io.Copy(io.Discard, r.Body)
				w.WriteHeader(204)
			})
			body := &observedBody{Reader: strings.NewReader("secret")}
			r, _ := http.NewRequest("POST", testOrigin+"/", body)
			r.ContentLength = 10
			if mode == "long" {
				r.ContentLength = 2
				body.Reader = &countedReader{reader: strings.NewReader(strings.Repeat("x", 10000))}
			}
			if mode == "early" {
				blocked := &blockingBody{entered: make(chan struct{}), closed: make(chan struct{})}
				r.Body = readerCloser{Reader: io.MultiReader(strings.NewReader(strings.Repeat("x", 16*1024)), blocked), Closer: blocked}
				r.ContentLength = 1024 * 1024
			}
			ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
			result, err := f.client.Do(ctx, Request{Origin: testOrigin, HTTP: r})
			close(release)
			cancel()
			if err == nil || result.RequestComplete || result.ResponseText != "" || f.dials.Load() != 1 {
				t.Fatalf("%s: %+v %v", mode, result, err)
			}
			if mode == "long" && body.Reader.(*countedReader).bytes > 3 {
				t.Fatal("mismatched body drained")
			}
			if mode == "early" && (result.StatusCode != 200 || result.RemoteOutcome != constants.CallAPIRemoteResponseReceived) {
				t.Fatalf("early response was not actually observed: %+v %v", result, err)
			}
		}
	})
}

type countedReader struct {
	reader io.Reader
	bytes  int
}

func (r *countedReader) Read(p []byte) (int, error) {
	n, err := r.reader.Read(p)
	r.bytes += n
	return n, err
}

type errorReader struct{}

func (errorReader) Read([]byte) (int, error) { return 0, errors.New("secret body failure") }

type readerCloser struct {
	io.Reader
	io.Closer
}
