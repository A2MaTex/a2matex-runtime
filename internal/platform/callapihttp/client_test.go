package callapihttp

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"errors"
	contract "github.com/A2MaTex/a2matex-runtime/internal/execution/callapi"
	httphandler "github.com/A2MaTex/a2matex-runtime/internal/handlers/callapi"
	"github.com/A2MaTex/a2matex-runtime/internal/handlers/registry"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
	xerror "github.com/A2MaTex/a2matex-runtime/pkg/x-error"
)

const testOrigin = "https://api.example.com"

var publicAddress = netip.MustParseAddr("8.8.8.8")

type testReceiver struct {
	server *httptest.Server
	client *Client
	seen   atomic.Int64
	dials  atomic.Int64
}

// Only tests map a vetted public socket to a local receiver. The connection reports
// the expected peer, while the real TLS handshake still verifies the origin name.
type testPeer struct {
	net.Conn
	peer net.Addr
}

func (c testPeer) RemoteAddr() net.Addr { return c.peer }

func receiver(t *testing.T, handler http.HandlerFunc) *testReceiver {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	certificate := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test Call API"},
		DNSNames:  []string{"api.example.com", "other.example.com"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true, IsCA: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, certificate, certificate, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	f := &testReceiver{client: New()}
	f.server = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.seen.Add(1)
		handler(w, r)
	}))
	f.server.Config.ErrorLog = log.New(io.Discard, "", 0)
	f.server.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}, NextProtos: []string{"http/1.1"}}
	f.server.StartTLS()
	f.client.roots = x509.NewCertPool()
	f.client.roots.AddCert(leaf)
	f.client.resolve = func(context.Context, string, string) ([]netip.Addr, error) {
		return []netip.Addr{publicAddress}, nil
	}
	f.client.dial = func(ctx context.Context, network, address string) (net.Conn, error) {
		f.dials.Add(1)
		conn, err := (&net.Dialer{}).DialContext(ctx, network, f.server.Listener.Addr().String())
		if err != nil {
			return nil, err
		}
		endpoint := netip.MustParseAddrPort(address)
		return testPeer{Conn: conn, peer: net.TCPAddrFromAddrPort(endpoint)}, nil
	}
	t.Cleanup(func() { f.client.Close(); f.server.Close() })
	return f
}

func send(t *testing.T, c *Client, method, target string, body io.Reader, guard func(context.Context) error) (Result, error) {
	t.Helper()
	request, err := http.NewRequest(method, target, body)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	return c.Do(ctx, Request{Origin: "https://" + request.URL.Host, HTTP: request, BeforeSend: guard})
}

func requireCode(t *testing.T, err error, code string) {
	t.Helper()
	var command xerror.CommandError
	if !errors.As(err, &command) || command.Code != code || command.Retryable {
		t.Fatalf("code=%s: %v", code, err)
	}
	if strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), "api.example.com") {
		t.Fatalf("sensitive error: %v", err)
	}
}

func TestTLSIsolationAndOneSend(t *testing.T) {
	t.Run("headers origins TLS and concurrent request isolation", func(t *testing.T) {
		t.Setenv("HTTPS_PROXY", "http://secret.invalid:1234")
		var bad atomic.Bool
		f := receiver(t, func(w http.ResponseWriter, r *http.Request) {
			if r.ProtoMajor != 1 || r.Header.Get("Accept-Encoding") != "identity" || r.Header.Get("Cookie") != "" ||
				r.Header.Get("Proxy-Authorization") != "" || r.TLS.ServerName != r.Host {
				bad.Store(true)
			}
			_, _ = io.WriteString(w, r.Header.Get("Authorization"))
		})
		var wg sync.WaitGroup
		for _, origin := range []string{testOrigin, "https://other.example.com"} {
			wg.Add(1)
			go func() {
				defer wg.Done()
				r, _ := http.NewRequest("POST", origin+"/test", strings.NewReader("data"))
				r.Header.Set("Authorization", origin)
				ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
				defer cancel()
				result, err := f.client.Do(ctx, Request{Origin: origin, HTTP: r})
				if err != nil || result.ResponseText != origin || !result.RequestComplete {
					t.Errorf("%+v %v", result, err)
				}
				if r.Header.Get("Accept-Encoding") != "" || r.Close {
					t.Error("caller request mutated")
				}
			}()
		}
		wg.Wait()
		if bad.Load() || f.seen.Load() != 2 || f.dials.Load() != 2 {
			t.Fatal("credential/protocol/connection isolation failed")
		}
	})
	t.Run("redirects are results not another request", func(t *testing.T) {
		for _, status := range []int{301, 302, 307, 308} {
			f := receiver(t, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Location", "https://127.0.0.1/secret")
				w.WriteHeader(status)
			})
			result, err := send(t, f.client, "GET", testOrigin+"/", nil, nil)
			if err != nil || result.StatusCode != status || f.seen.Load() != 1 {
				t.Fatalf("%+v %v", result, err)
			}
		}
	})
	t.Run("disconnect never replays even replayable requests", func(t *testing.T) {
		for _, method := range []string{"GET", "POST"} {
			f := receiver(t, func(w http.ResponseWriter, _ *http.Request) {
				conn, _, err := w.(http.Hijacker).Hijack()
				if err == nil {
					_ = conn.Close()
				}
			})
			r, _ := http.NewRequest(method, testOrigin+"/secret?q=secret", strings.NewReader("secret"))
			if method == "GET" {
				r.Body, r.ContentLength = nil, 0
			}
			r.Header.Set("Idempotency-Key", "secret")
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			result, err := f.client.Do(ctx, Request{Origin: testOrigin, HTTP: r})
			cancel()
			requireCode(t, err, constants.HTTPOutcomeUnknown)
			if errors.Is(err, context.Canceled) || result.RemoteOutcome != constants.CallAPIRemoteUnknown || f.seen.Load() != 1 || f.dials.Load() != 1 {
				t.Fatalf("replay or incorrect state: %+v %v", result, err)
			}
		}
	})
	t.Run("TLS identity and authority denial send no request", func(t *testing.T) {
		for _, mode := range []string{"wrong-name", "untrusted", "guard", "guard-cancel"} {
			f := receiver(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) })
			f.client.resolve = func(context.Context, string, string) ([]netip.Addr, error) {
				return []netip.Addr{publicAddress, netip.MustParseAddr("1.1.1.1")}, nil
			}
			origin := testOrigin
			if mode == "wrong-name" {
				origin = "https://wrong.example.com"
			}
			if mode == "untrusted" {
				f.client.roots = x509.NewCertPool()
			}
			control := errors.New("controlled authorization hold")
			var guard func(context.Context) error
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			if mode == "guard" {
				guard = func(context.Context) error { return control }
			}
			if mode == "guard-cancel" {
				guard = func(context.Context) error { cancel(); return nil }
			}
			r, _ := http.NewRequest("POST", origin+"/", strings.NewReader("secret"))
			result, err := f.client.Do(ctx, Request{Origin: origin, HTTP: r, BeforeSend: guard})
			cancel()
			if mode == "guard" {
				if !errors.Is(err, control) {
					t.Fatal(err)
				}
			} else if mode == "guard-cancel" {
				if !errors.Is(err, context.Canceled) {
					t.Fatal(err)
				}
			} else {
				requireCode(t, err, constants.HTTPDestinationBlocked)
			}
			if result.RemoteOutcome != constants.CallAPIRemoteNotSent || f.seen.Load() != 0 || f.dials.Load() != 1 {
				t.Fatalf("dispatch after denial: %+v %v", result, err)
			}
		}
	})
}

type blockingBody struct {
	entered chan struct{}
	closed  chan struct{}
	once    sync.Once
	reads   atomic.Int64
}

func (b *blockingBody) Read([]byte) (int, error) {
	b.reads.Add(1)
	b.once.Do(func() { close(b.entered) })
	<-b.closed
	return 0, io.ErrClosedPipe
}
func (b *blockingBody) Close() error {
	select {
	case <-b.closed:
	default:
		close(b.closed)
	}
	return nil
}

type blockedWriteConn struct {
	net.Conn
	active    atomic.Bool
	entered   chan struct{}
	closed    chan struct{}
	writeOnce sync.Once
	closeOnce sync.Once
}

func (c *blockedWriteConn) Write(p []byte) (int, error) {
	if c.active.Load() {
		c.writeOnce.Do(func() { close(c.entered) })
		<-c.closed
		return 0, net.ErrClosed
	}
	return c.Conn.Write(p)
}

func (c *blockedWriteConn) Close() error {
	c.closeOnce.Do(func() { close(c.closed) })
	return c.Conn.Close()
}

func TestCancellationAndCleanup(t *testing.T) {
	for _, phase := range []string{"dns", "tcp", "tls", "request-body", "request-write", "response-body"} {
		t.Run(phase, func(t *testing.T) {
			entered := make(chan struct{})
			f := receiver(t, func(w http.ResponseWriter, r *http.Request) {
				if phase == "request-body" {
					_, _ = io.Copy(io.Discard, r.Body)
					return
				}
				w.WriteHeader(200)
				w.(http.Flusher).Flush()
				if phase == "response-body" {
					close(entered)
					<-r.Context().Done()
				}
			})
			if phase == "dns" {
				f.client.resolve = func(ctx context.Context, _, _ string) ([]netip.Addr, error) {
					close(entered)
					<-ctx.Done()
					return nil, ctx.Err()
				}
			}
			if phase == "tcp" {
				f.client.dial = func(ctx context.Context, _, _ string) (net.Conn, error) {
					close(entered)
					<-ctx.Done()
					return nil, ctx.Err()
				}
			}
			var peer net.Conn
			if phase == "tls" {
				f.client.dial = func(context.Context, string, string) (net.Conn, error) {
					local, remote := net.Pipe()
					peer = remote
					close(entered)
					return testPeer{Conn: local, peer: &net.TCPAddr{IP: net.ParseIP("8.8.8.8"), Port: 443}}, nil
				}
			}
			var body io.Reader
			var guard func(context.Context) error
			if phase == "request-write" {
				original := f.client.dial
				var writeConn *blockedWriteConn
				f.client.dial = func(ctx context.Context, network, address string) (net.Conn, error) {
					conn, err := original(ctx, network, address)
					if err != nil {
						return nil, err
					}
					writeConn = &blockedWriteConn{Conn: conn, entered: entered, closed: make(chan struct{})}
					return writeConn, nil
				}
				guard = func(context.Context) error { writeConn.active.Store(true); return nil }
			}
			blocked := &blockingBody{entered: entered, closed: make(chan struct{})}
			if phase == "request-body" {
				body = blocked
			}
			r, _ := http.NewRequest("POST", testOrigin+"/", body)
			if body != nil {
				r.ContentLength = 10
			}
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			done := make(chan error, 1)
			results := make(chan Result, 1)
			go func() {
				result, err := f.client.Do(ctx, Request{Origin: testOrigin, HTTP: r, BeforeSend: guard})
				results <- result
				done <- err
			}()
			select {
			case <-entered:
			case <-ctx.Done():
				t.Fatal("phase not reached")
			}
			cancel()
			select {
			case err := <-done:
				if !errors.Is(err, context.Canceled) {
					t.Fatal(err)
				}
			case <-time.After(time.Second):
				t.Fatal("cancellation did not join")
			}
			if peer != nil {
				_ = peer.Close()
			}
			result := <-results
			if phase == "request-write" && (result.RemoteOutcome != constants.CallAPIRemoteUnknown || f.seen.Load() != 0) {
				t.Fatal("unconfirmed write must remain conservatively unknown", result)
			}
			if phase == "request-body" {
				select {
				case <-blocked.closed:
				default:
					t.Fatal("body remains open")
				}
				if blocked.reads.Load() != 1 {
					t.Fatal("unexpected repeated body reads")
				}
			}
		})
	}
	t.Run("cancelling one request leaves another usable", func(t *testing.T) {
		entered := make(chan struct{})
		f := receiver(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/hold" {
				close(entered)
				<-r.Context().Done()
				return
			}
			_, _ = io.WriteString(w, "healthy")
		})
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		r, _ := http.NewRequest("GET", testOrigin+"/hold", nil)
		done := make(chan error, 1)
		go func() { _, err := f.client.Do(ctx, Request{Origin: testOrigin, HTTP: r}); done <- err }()
		select {
		case <-entered:
		case <-ctx.Done():
			t.Fatal("request did not start")
		}
		f.client.Close()
		f.client.Close()
		result, err := send(t, f.client, "GET", testOrigin+"/healthy", nil, nil)
		if err != nil || result.ResponseText != "healthy" {
			t.Fatalf("%+v %v", result, err)
		}
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	})
	t.Run("deadline and early cancelled call", func(t *testing.T) {
		c := New()
		defer c.Close()
		c.resolve = func(ctx context.Context, _, _ string) ([]netip.Addr, error) { <-ctx.Done(); return nil, ctx.Err() }
		r, _ := http.NewRequest("GET", testOrigin+"/", nil)
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Millisecond)
		defer cancel()
		_, err := c.Do(ctx, Request{Origin: testOrigin, HTTP: r})
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal(err)
		}
		ctx, cancel = context.WithCancel(t.Context())
		cancel()
		_, err = c.Do(ctx, Request{Origin: testOrigin, HTTP: r})
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	})
}

// Exercise the registered handler's body/response path through the real TLS client.
func TestCallAPIHandlerTLSComposition(t *testing.T) {
	for _, mode := range []string{"JSON", "FORM", "MULTIPART"} {
		t.Run(mode, func(t *testing.T) {
			f := receiver(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "POST" || r.Header.Get("Authorization") != "Bearer private-token" {
					t.Error("request/auth mismatch")
				}
				data, err := io.ReadAll(r.Body)
				if err != nil || int64(len(data)) != r.ContentLength || len(data) == 0 {
					t.Error("incomplete body", err)
				}
				if mode == "MULTIPART" && !strings.Contains(string(data), "png-test-payload") {
					t.Error("missing streamed evidence")
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"data":{"accessToken":"private-result"}}`)
			})
			var config map[string]json.RawMessage
			body := `{"type":"JSON","template":{"name":"Sách"},"slots":[]}`
			inputs := map[string]json.RawMessage{"requestPath": json.RawMessage(`"/test"`), "token": json.RawMessage(`"private-token"`)}
			if mode == "FORM" {
				body = `{"type":"FORM","fields":[{"name":"name","inputKey":"name"}]}`
				inputs["name"] = json.RawMessage(`"Sách"`)
			}
			const id = "b4c35cce-a51a-49a5-a2cb-4ad1f561b2ac"
			if mode == "MULTIPART" {
				body = `{"type":"MULTIPART","fields":[{"name":"evidence","inputKey":"file","type":"ARTIFACT"}],"artifactRetention":"KEEP"}`
				inputs["file"] = json.RawMessage(`"` + id + `"`)
			}
			raw := `{"method":"POST","origin":"https://api.example.com","query":[],"headers":[],"authorization":{"type":"BEARER","inputKey":"token"},"body":` + body + `,"responseMode":"REQUIRE_2XX","responseFields":[{"name":"accessToken","pointer":"/data/accessToken","type":"string","required":true}]}`
			if err := json.Unmarshal([]byte(raw), &config); err != nil {
				t.Fatal(err)
			}
			guard, observed := 0, 0
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			call := registry.Invocation{Config: config, Inputs: inputs,
				AcquireHTTPArtifacts: func(context.Context, []string) ([]contract.UploadPart, error) {
					return []contract.UploadPart{{ID: id, Filename: id + ".png", MediaType: "image/png", ByteLength: int64(len("png-test-payload")), Reader: io.NopCloser(strings.NewReader("png-test-payload"))}}, nil
				},
				SendHTTP: func(ctx context.Context, r *http.Request) (contract.Result, error) {
					return f.client.Do(ctx, Request{Origin: testOrigin, HTTP: r, ReadResponseJSON: true, BeforeSend: func(context.Context) error { guard++; return nil }})
				},
				ObserveHTTP: func(s contract.AttemptSummary) error {
					observed++
					if !s.Successful() {
						t.Error(s)
					}
					return nil
				},
			}
			output, err := httphandler.Invoke(ctx, call)
			if err != nil || output["accessToken"] != "private-result" || f.seen.Load() != 1 || guard != 1 || observed != 1 {
				t.Fatal(output, err, f.seen.Load(), guard, observed)
			}
		})
	}
}
