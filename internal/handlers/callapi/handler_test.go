package callapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	contract "github.com/A2MaTex/a2matex-runtime/internal/execution/callapi"
	"github.com/A2MaTex/a2matex-runtime/internal/execution/ir"
	"github.com/A2MaTex/a2matex-runtime/internal/handlers/registry"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
	xerror "github.com/A2MaTex/a2matex-runtime/pkg/x-error"
)

const baseConfig = `{"method":"POST","origin":"https://api.example.com","query":[],"headers":[],"authorization":{"type":"NONE"},"body":{"type":"NONE"},"responseMode":"REQUIRE_2XX"}`

func invocationFor(t *testing.T, body string, inputs ir.Object) registry.Invocation {
	t.Helper()
	call := registry.Invocation{Inputs: inputs}
	raw := strings.Replace(baseConfig, `{"type":"NONE"},"responseMode"`, body+`,"responseMode"`, 1)
	if err := json.Unmarshal([]byte(raw), &call.Config); err != nil {
		t.Fatal(err)
	}
	return call
}
func scalar(value any) json.RawMessage { raw, _ := json.Marshal(value); return raw }
func attempt(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	t.Cleanup(cancel)
	return ctx
}
func response() contract.Result {
	return contract.Result{StatusCode: 200, RemoteOutcome: constants.CallAPIRemoteResponseReceived, RequestComplete: true, ResponseText: "private preview"}
}

func TestEncodingAndAuth(t *testing.T) {
	for _, mode := range []string{"NONE", "JSON", "FORM", "MULTIPART"} {
		t.Run(mode, func(t *testing.T) {
			inputs := ir.Object{"requestPath": scalar("/v1/a b/100%/café")}
			body := `{"type":"` + mode + `"}`
			switch mode {
			case "JSON":
				body = `{"type":"JSON","template":{"name":"","nested":[false,0],"nil":null},"slots":[{"pointer":"/name","inputKey":"name"},{"pointer":"/nested/0","inputKey":"flag"},{"pointer":"/nested/1","inputKey":"count"}]}`
			case "FORM":
				body = `{"type":"FORM","fields":[{"name":"name","inputKey":"name"},{"name":"n","inputKey":"flag"},{"name":"n","inputKey":"count"}]}`
			case "MULTIPART":
				body = `{"type":"MULTIPART","fields":[{"name":"name","inputKey":"name","type":"TEXT"},{"name":"n","inputKey":"flag","type":"TEXT"},{"name":"n","inputKey":"count","type":"TEXT"}],"artifactRetention":"KEEP"}`
			}
			if mode != "NONE" {
				inputs["name"], inputs["flag"], inputs["count"] = scalar("Sách 📷 &="), scalar(false), scalar(0)
			}
			call := invocationFor(t, body, inputs)
			call.Config["authorization"] = scalar(map[string]any{"type": "BEARER", "inputKey": "token"})
			inputs["token"] = scalar("private-token")
			call.Config["query"] = json.RawMessage(`[{"name":"q","inputKey":"query"},{"name":"q","inputKey":"second"}]`)
			inputs["query"], inputs["second"] = scalar("a & b"), scalar(true)
			observed, sends := 0, 0
			call.ObserveHTTP = func(s contract.AttemptSummary) error {
				observed++
				if !s.Successful() {
					t.Fatal(s)
				}
				return nil
			}
			call.SendHTTP = func(_ context.Context, r *http.Request) (contract.Result, error) {
				sends++
				if r.URL.EscapedPath() != "/v1/a%20b/100%25/caf%C3%A9" || r.URL.RawQuery != "q=a+%26+b&q=true" || r.Header.Get("Authorization") != "Bearer private-token" || r.GetBody != nil {
					t.Fatal("incorrect request encoding")
				}
				var data []byte
				var err error
				if r.Body != nil {
					data, err = io.ReadAll(r.Body)
					if err != nil || int64(len(data)) != r.ContentLength {
						t.Fatal(len(data), r.ContentLength, err)
					}
				}
				switch mode {
				case "NONE":
					if len(data) != 0 {
						t.Fatal("unexpected body")
					}
				case "JSON":
					var decoded any
					if json.Unmarshal(data, &decoded) != nil || !reflect.DeepEqual(decoded, map[string]any{"name": "Sách 📷 &=", "nested": []any{false, float64(0)}, "nil": nil}) {
						t.Fatal(string(data))
					}
				case "FORM":
					if string(data) != "name=S%C3%A1ch+%F0%9F%93%B7+%26%3D&n=false&n=0" {
						t.Fatal(string(data))
					}
				case "MULTIPART":
					_, params, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
					reader := multipart.NewReader(strings.NewReader(string(data)), params["boundary"])
					for _, want := range []string{"Sách 📷 &=", "false", "0"} {
						part, e := reader.NextPart()
						if e != nil {
							t.Fatal(e)
						}
						b, _ := io.ReadAll(part)
						if string(b) != want {
							t.Fatal(string(b))
						}
					}
				}
				return response(), nil
			}
			output, err := Invoke(attempt(t), call)
			if err != nil || sends != 1 || observed != 1 || output["responseText"] != "private preview" {
				t.Fatal(output, err, sends, observed)
			}
		})
	}
	// API keys are explicit request data, including query placement.
	for _, placement := range []string{"HEADER", "QUERY"} {
		call := invocationFor(t, `{"type":"NONE"}`, ir.Object{"requestPath": scalar("/"), "key": scalar("secret&key")})
		call.Config["authorization"] = json.RawMessage(`{"type":"API_KEY","name":"X-Key","placement":"` + placement + `","inputKey":"key"}`)
		call.ObserveHTTP = func(contract.AttemptSummary) error { return nil }
		call.SendHTTP = func(_ context.Context, r *http.Request) (contract.Result, error) {
			if placement == "HEADER" && r.Header.Get("X-Key") != "secret&key" || placement == "QUERY" && r.URL.RawQuery != "X-Key=secret%26key" {
				t.Fatal("API key encoding")
			}
			return response(), nil
		}
		if _, err := Invoke(attempt(t), call); err != nil {
			t.Fatal(err)
		}
	}
}

func TestResponseAndErrorPrecedence(t *testing.T) {
	for _, name := range []string{"mapped", "default", "reject status", "return status", "read first", "joined transport", "cancel", "invalid inputs", "body budget"} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(attempt(t))
			defer cancel()
			call := invocationFor(t, `{"type":"NONE"}`, ir.Object{"requestPath": scalar("/")})
			call.Config["responseFields"] = json.RawMessage(`[{"name":"token","pointer":"/data/token","type":"string","required":false,"defaultValue":""}]`)
			result := response()
			result.ResponseJSON = []byte(`{"data":{"token":"private-token"}}`)
			var transferErr error
			want := ""
			switch name {
			case "default":
				result.ResponseJSON = []byte(`{"data":null}`)
			case "reject status":
				result.StatusCode = 404
				result.ResponseJSON = []byte("not json")
				want = constants.HTTPStatusRejected
			case "return status":
				result.StatusCode = 404
				result.ResponseJSON = []byte("not json")
				call.Config["responseMode"] = scalar("RETURN_STATUS")
				want = constants.HTTPResponseExtractionFailed
			case "read first":
				result.StatusCode = 404
				transferErr = errors.Join(xerror.CommandError{Code: constants.HTTPResponseExtractionFailed, Message: "secret"}, nil)
				want = constants.HTTPResponseExtractionFailed
			case "joined transport":
				transferErr = errors.Join(xerror.CommandError{Code: constants.HTTPOutcomeUnknown, Message: "private-url"}, context.DeadlineExceeded)
				want = constants.HTTPOutcomeUnknown
			case "cancel":
				want = "cancel"
			case "invalid inputs":
				call.Inputs["extra"] = scalar("secret")
				want = constants.CommandInputUnsupported
			case "body budget":
				call.Config["body"] = json.RawMessage(`{"type":"FORM","fields":[{"name":"x","inputKey":"long"}]}`)
				call.Inputs["long"] = scalar(strings.Repeat("é", constants.CallAPIMaxTextBodyBytes))
				want = constants.CommandInputUnsupported
			}
			observations, sends := 0, 0
			call.ObserveHTTP = func(s contract.AttemptSummary) error {
				observations++
				if !s.Valid() {
					t.Fatal(s)
				}
				if transferErr != nil && s.ResponseTruncated != nil {
					t.Fatal("failed read fabricated prefix evidence")
				}
				return nil
			}
			call.SendHTTP = func(context.Context, *http.Request) (contract.Result, error) {
				sends++
				if name == "cancel" {
					cancel()
				}
				return result, transferErr
			}
			output, err := Invoke(ctx, call)
			if observations != 1 || sends > 1 {
				t.Fatal(observations, sends)
			}
			if want == "" {
				if err != nil || output["token"] != map[bool]string{true: "", false: "private-token"}[name == "default"] {
					t.Fatal(output, err)
				}
				return
			}
			if output != nil || err == nil {
				t.Fatal(output, err)
			}
			if want == "cancel" {
				if !errors.Is(err, context.Canceled) {
					t.Fatal(err)
				}
				return
			}
			var command xerror.CommandError
			if !errors.As(err, &command) || command.Code != want || command.Retryable || strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), "private-url") {
				t.Fatal(err)
			}
			if _, multi := errors.Unwrap(err).(interface{ Unwrap() []error }); multi {
				t.Fatal("multi-cause transport escaped adapter")
			}
		})
	}
}

func TestMultipartStreamingAndLifetime(t *testing.T) {
	const id = "b4c35cce-a51a-49a5-a2cb-4ad1f561b2ac"
	for _, short := range []bool{false, true} {
		t.Run(map[bool]string{false: "duplicate files", true: "short file"}[short], func(t *testing.T) {
			call := invocationFor(t, `{"type":"MULTIPART","fields":[{"name":"evidence","inputKey":"file","type":"ARTIFACT"},{"name":"note","inputKey":"note","type":"TEXT"},{"name":"evidence","inputKey":"copy","type":"ARTIFACT"}],"artifactRetention":"RELEASE_AFTER_CONFIRM"}`, ir.Object{"requestPath": scalar("/"), "file": scalar(id), "copy": scalar(id), "note": scalar("đã chụp")})
			acquired, reads := 0, 0
			call.AcquireHTTPArtifacts = func(_ context.Context, ids []string) ([]contract.UploadPart, error) {
				acquired++
				if !reflect.DeepEqual(ids, []string{id, id}) {
					t.Fatal(ids)
				}
				parts := make([]contract.UploadPart, 2)
				for i := range parts {
					parts[i] = contract.UploadPart{ID: id, Filename: id + ".png", MediaType: "image/png", ByteLength: 3, Reader: &countReader{Reader: strings.NewReader("png"), reads: &reads}}
				}
				if short {
					parts[0].Reader = io.NopCloser(strings.NewReader("p"))
				}
				return parts, nil
			}
			call.ObserveHTTP = func(contract.AttemptSummary) error { return nil }
			call.SendHTTP = func(_ context.Context, r *http.Request) (contract.Result, error) {
				if reads != 0 {
					t.Fatal("artifact was buffered during preparation")
				}
				data, err := io.ReadAll(r.Body)
				if short {
					if !errors.Is(err, io.ErrUnexpectedEOF) {
						t.Fatal(err)
					}
					return contract.Result{RemoteOutcome: constants.CallAPIRemoteUnknown}, xerror.CommandError{Code: constants.HTTPTransportFailed}
				}
				if err != nil || int64(len(data)) != r.ContentLength {
					t.Fatal(len(data), r.ContentLength, err)
				}
				_, params, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
				reader := multipart.NewReader(strings.NewReader(string(data)), params["boundary"])
				for i, want := range []string{"png", "đã chụp", "png"} {
					part, e := reader.NextPart()
					if e != nil {
						t.Fatal(e)
					}
					b, _ := io.ReadAll(part)
					if string(b) != want || i != 1 && part.FileName() != id+".png" {
						t.Fatal(string(b), part.FileName())
					}
				}
				return response(), nil
			}
			output, err := Invoke(attempt(t), call)
			if acquired != 1 || !short && (err != nil || output["uploadedBytes"] != int64(6)) || short && err == nil {
				t.Fatal(output, err, acquired)
			}
		})
	}
}

type countReader struct {
	io.Reader
	reads *int
}

func (r *countReader) Read(p []byte) (int, error) { *r.reads++; return r.Reader.Read(p) }
func (*countReader) Close() error                 { return nil }

func TestMultipartCloseUnblocksActiveRead(t *testing.T) {
	reader := &blockedArtifact{entered: make(chan struct{}), closed: make(chan struct{})}
	body := &segmentedBody{reader: io.MultiReader(strings.NewReader("header"), reader), closers: []io.ReadCloser{reader}}
	done := make(chan error, 1)
	go func() { _, err := io.Copy(io.Discard, body); done <- err }()
	select {
	case <-reader.entered:
	case <-time.After(time.Second):
		t.Fatal("reader never entered")
	}
	if err := body.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if !errors.Is(err, io.ErrClosedPipe) {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("Close did not unblock read")
	}
	if err := body.Close(); err != nil {
		t.Fatal("Close not idempotent", err)
	}
}

type blockedArtifact struct {
	entered, closed chan struct{}
	once            sync.Once
}

func (r *blockedArtifact) Read([]byte) (int, error) {
	close(r.entered)
	<-r.closed
	return 0, io.ErrClosedPipe
}
func (r *blockedArtifact) Close() error { r.once.Do(func() { close(r.closed) }); return nil }
