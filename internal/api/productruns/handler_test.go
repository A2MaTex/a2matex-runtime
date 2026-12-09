package productruns

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"github.com/A2MaTex/a2matex-runtime/internal/execution"
	"github.com/A2MaTex/a2matex-runtime/internal/services/productrun"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
	xerror "github.com/A2MaTex/a2matex-runtime/pkg/x-error"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

type stub struct {
	err         error
	calls       int
	replayed    bool
	disposition constants.GroupControlDisposition
}

func (s *stub) Start(context.Context, productrun.Request) (productrun.Result, error) {
	s.calls++
	return productrun.Result{Snapshot: productrun.Snapshot{RunGroup: execution.RunGroup{ID: testID}}, Replayed: s.replayed}, s.err
}
func (s *stub) ByID(context.Context, string) (productrun.Snapshot, error) {
	s.calls++
	return productrun.Snapshot{RunGroup: execution.RunGroup{ID: testID}}, s.err
}
func (s *stub) Active(context.Context) (productrun.Snapshot, error) {
	return s.ByID(context.Background(), testID)
}
func (s *stub) Action(context.Context, string, string) (productrun.Snapshot, constants.GroupControlDisposition, error) {
	snap, err := s.ByID(context.Background(), testID)
	return snap, s.disposition, err
}

const testID = "11111111-1111-4111-8111-111111111111"

func body() string {
	return `{"requestId":"` + uuid.NewString() + `","runtimeSessionId":"` + uuid.NewString() + `","authorization":{"lease":"lease","keyEnvelope":{"releaseId":"` + testID + `","algorithm":"RSA-OAEP-SHA256","runtimeSessionId":"` + testID + `","runtimeKeyThumbprint":"hash","encryptedKey":"encrypted"},"serverTime":"2026-11-27T10:00:00.000Z"},"devices":[{"adbSerial":"device-a","inputs":{}}]}`
}
func router(s *stub) *gin.Engine {
	gin.SetMode(gin.ReleaseMode)
	r := gin.New()
	h := NewHandler(s)
	r.POST("/product-runs", h.Start)
	r.GET("/product-runs/active", h.Active)
	r.GET("/product-runs/:runGroupId", h.ByID)
	r.GET("/product-runs/:runGroupId/authorization", h.Authorization)
	r.POST("/product-runs/:runGroupId/actions", h.Action)
	r.POST("/product-runs/:runGroupId/authorization/renew", h.Renew)
	r.POST("/product-runs/:runGroupId/authorization/reauthorize", h.Reauthorize)
	return r
}
func call(r http.Handler, method, path, body, root string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if root != "" {
		req.Header.Set(constants.ProductPackageDirectoryHeader, root)
	}
	out := httptest.NewRecorder()
	r.ServeHTTP(out, req)
	return out
}
func TestStrictProductRequests(t *testing.T) {
	root := url.PathEscape(filepath.Join(t.TempDir(), "products"))
	for _, tc := range []struct {
		name, body, path, root string
		want                   int
	}{
		{"valid", body(), "/product-runs", root, 201},
		{"no root", body(), "/product-runs", "", 400},
		{"query", body(), "/product-runs?", root, 400},
		{"unknown", strings.Replace(body(), `"devices":`, `"userId":"private","devices":`, 1), "/product-runs", root, 400},
		{"duplicate input", strings.Replace(body(), `"inputs":{}`, `"inputs":{"a":1,"\u0061":2}`, 1), "/product-runs", root, 400},
		{"root array", "[]", "/product-runs", root, 400},
		{"null envelope", strings.Replace(body(), `"keyEnvelope":{`, `"keyEnvelope":null,"extra":{`, 1), "/product-runs", root, 400},
		{"wrong device", strings.Replace(body(), "device-a", "bad serial", 1), "/product-runs", root, 400},
		{"empty devices", strings.Replace(body(), `[{"adbSerial":"device-a","inputs":{}}]`, `[]`, 1), "/product-runs", root, 400},
		{"oversize", strings.Repeat(" ", constants.RunRequestMaxContentBytes+1), "/product-runs", root, 413},
	} {
		t.Run(tc.name, func(t *testing.T) {
			service := &stub{}
			out := call(router(service), "POST", tc.path, tc.body, tc.root)
			if out.Code != tc.want {
				t.Fatal(out.Code, out.Body.String())
			}
			if tc.want >= 400 && service.calls != 0 {
				t.Fatal("invalid called service")
			}
		})
	}
}
func TestProductFailureMappingAndControls(t *testing.T) {
	root := url.PathEscape(t.TempDir())
	for _, tc := range []struct {
		err  error
		want int
		code string
	}{
		{xerror.ErrProductRunConflict, 409, "IDEMPOTENCY_CONFLICT"}, {xerror.ErrProductRunUnavailable, 503, "INTERNAL_ERROR"}, {xerror.ErrProductSessionUnavailable, 409, "AUTHORIZATION_SESSION_UNAVAILABLE"}, {xerror.ErrExecutionLeaseInvalid, 422, "AUTHORIZATION_INVALID"}, {xerror.ErrProductKeyEnvelopeInvalid, 422, "AUTHORIZATION_INVALID"}, {xerror.ErrProductPackageInvalid, 422, "VALIDATION_FAILED"}, {xerror.ErrExecutionCommitUnknown, 500, "PERSISTENCE_FAILED"}, {xerror.ErrExecutionNotFound, 404, "RESOURCE_NOT_FOUND"}, {&productrun.DeviceRejection{Code: constants.DeviceOffline}, 422, constants.DeviceOffline},
	} {
		s := &stub{err: tc.err}
		out := call(router(s), "POST", "/product-runs", body(), root)
		var v struct {
			Error struct {
				Code, Message string
				Retryable     bool
			}
		}
		if json.Unmarshal(out.Body.Bytes(), &v) != nil || out.Code != tc.want || v.Error.Code != tc.code || v.Error.Retryable {
			t.Fatal(out.Code, out.Body.String())
		}
	}
	for _, tc := range []struct {
		err         error
		disposition constants.GroupControlDisposition
		status      int
	}{
		{nil, constants.GroupControlAccepted, 202}, {nil, constants.GroupControlAlreadyTarget, 200}, {xerror.ErrExecutionControlState, "", 409}, {xerror.ErrProductAuthorizationExpired, "", 409},
	} {
		s := &stub{err: tc.err, disposition: tc.disposition}
		out := call(router(s), "POST", "/product-runs/"+testID+"/actions", `{"action":"RESUME"}`, "")
		if out.Code != tc.status {
			t.Fatal(out.Code, out.Body.String())
		}
		if tc.err != nil && !strings.Contains(out.Body.String(), `"snapshot"`) {
			t.Fatal("no safe conflict")
		}
	}
	for _, path := range []string{"/product-runs/active?", "/product-runs/bad", "/product-runs/" + testID + "?x=1"} {
		out := call(router(&stub{}), "GET", path, "", "")
		if out.Code != 400 {
			t.Fatal(path, out.Code)
		}
	}
}

func (s *stub) Renew(context.Context, string, productrun.RenewalRequest) (productrun.AuthorizationView, error) {
	s.calls++
	return productrun.AuthorizationView{ExecutionID: testID, Sequence: 2, State: "ACTIVE"}, s.err
}

func renewalBody() string {
	return `{"requestId":"` + testID + `","runtimeSessionId":"` + testID + `","authorization":{"lease":"compact","serverTime":"2026-11-28T12:00:00.000Z"}}`
}
func TestStrictRenewalTransport(t *testing.T) {
	path := "/product-runs/" + testID + "/authorization/renew"
	for _, tc := range []struct {
		name, body, path, root string
		want                   int
	}{
		{"valid", renewalBody(), path, "", 200},
		{"optional moved directory", renewalBody(), path, url.PathEscape(filepath.Join(t.TempDir(), "missing")), 200},
		{"invalid directory", renewalBody(), path, "%not-a-directory", 400},
		{"invalid route", renewalBody(), strings.Replace(path, testID, "bad", 1), "", 400},
		{"query", renewalBody(), path + "?", "", 400},
		{"unknown root", strings.Replace(renewalBody(), `"requestId":`, `"other":0,"requestId":`, 1), path, "", 400},
		{"duplicate", strings.Replace(renewalBody(), `"lease":`, `"lease":"one","lease":`, 1), path, "", 400},
		{"envelope", strings.Replace(renewalBody(), `"lease":`, `"keyEnvelope":{},"lease":`, 1), path, "", 400},
		{"null authorization", strings.Replace(renewalBody(), `{"lease":"compact","serverTime":"2026-11-28T12:00:00.000Z"}`, `null`, 1), path, "", 400},
		{"null token", strings.Replace(renewalBody(), `"compact"`, `null`, 1), path, "", 400},
		{"token type", strings.Replace(renewalBody(), `"compact"`, `1`, 1), path, "", 400},
		{"long token", strings.Replace(renewalBody(), `compact`, strings.Repeat("a", constants.ExecutionLeaseMaxBytes+1), 1), path, "", 400},
		{"bad time", strings.Replace(renewalBody(), `2026-11-28T12:00:00.000Z`, `2026-11-28T12:00:00+00:00`, 1), path, "", 400},
		{"trailing", renewalBody() + `{}`, path, "", 400},
		{"oversize", strings.Repeat(" ", constants.ProductAuthorizationMutationMaxBytes+1), path, "", 413},
	} {
		t.Run(tc.name, func(t *testing.T) {
			service := &stub{}
			out := call(router(service), "POST", tc.path, tc.body, tc.root)
			if out.Code != tc.want {
				t.Fatal(out.Code, out.Body.String())
			}
			if tc.want >= 400 && service.calls != 0 {
				t.Fatal("invalid request reached service")
			}
			if tc.want == 200 {
				var view productrun.AuthorizationView
				if json.Unmarshal(out.Body.Bytes(), &view) != nil || view.ExecutionID != testID || view.Sequence != 2 || out.Header().Get("Cache-Control") != "no-store" {
					t.Fatal("incorrect response", out.Body.String())
				}
			}
		})
	}
	for _, tc := range []struct {
		err    error
		status int
		code   string
	}{
		{xerror.ErrExecutionNotFound, 404, "RESOURCE_NOT_FOUND"},
		{xerror.ErrProductRunConflict, 409, "IDEMPOTENCY_CONFLICT"},
		{xerror.ErrProductSessionBusy, 409, "RUNTIME_BUSY"},
		{xerror.ErrExecutionControlState, 409, "INVALID_EXECUTION_STATE"},
		{xerror.ErrProductAuthorizationExpired, 409, "AUTHORIZATION_EXPIRED"},
		{xerror.ErrExecutionLeaseInvalid, 422, "AUTHORIZATION_INVALID"},
		{xerror.ErrProductRunUnavailable, 503, "INTERNAL_ERROR"},
		{xerror.ErrExecutionCommitUnknown, 500, "PERSISTENCE_FAILED"},
		{xerror.ErrExecutionStaleState, 500, "PERSISTENCE_FAILED"},
	} {
		out := call(router(&stub{err: tc.err}), "POST", path, renewalBody(), "")
		if out.Code != tc.status || !strings.Contains(out.Body.String(), tc.code) {
			t.Fatal(out.Code, out.Body.String())
		}
	}
	// Check actual bytes, not just Content-Length, and reject transport encodings.
	for _, kind := range []string{"unknown length", "gzip", "content-type"} {
		t.Run(kind, func(t *testing.T) {
			service := &stub{}
			request := httptest.NewRequest("POST", path, strings.NewReader(renewalBody()))
			request.Header.Set("Content-Type", "application/json")
			want := 400
			switch kind {
			case "unknown length":
				request.Body = io.NopCloser(strings.NewReader(strings.Repeat(" ", constants.ProductAuthorizationMutationMaxBytes+1)))
				request.ContentLength = -1
				want = 413
			case "gzip":
				request.Header.Set("Content-Encoding", "gzip")
			case "content-type":
				request.Header.Set("Content-Type", "text/plain")
			}
			out := httptest.NewRecorder()
			router(service).ServeHTTP(out, request)
			if out.Code != want || service.calls != 0 {
				t.Fatal(out.Code, out.Body.String())
			}
		})
	}
}

func (s *stub) Authorization(context.Context, string) (productrun.AuthorizationView, error) {
	s.calls++
	return productrun.AuthorizationView{ExecutionID: testID, State: "ACTIVE"}, s.err
}

func TestJ13AuthorizationRead(t *testing.T) {
	for _, tc := range []struct {
		name, path, body string
		header           bool
		cause            error
		status           int
	}{
		{"valid", "/product-runs/" + testID + "/authorization", "", false, nil, 200},
		{"bare query", "/product-runs/" + testID + "/authorization?", "", false, nil, 400},
		{"body", "/product-runs/" + testID + "/authorization", "{}", false, nil, 400},
		{"replay header", "/product-runs/" + testID + "/authorization", "", true, nil, 400},
		{"missing", "/product-runs/" + testID + "/authorization", "", false, xerror.ErrExecutionNotFound, 404},
		{"settling", "/product-runs/" + testID + "/authorization", "", false, xerror.ErrProductRunUnavailable, 503},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &stub{err: tc.cause}
			req := httptest.NewRequest("GET", tc.path, strings.NewReader(tc.body))
			if tc.header {
				req.Header.Set("Last-Event-ID", "1")
			}
			out := httptest.NewRecorder()
			router(s).ServeHTTP(out, req)
			if out.Code != tc.status {
				t.Fatal(out.Code, out.Body.String())
			}
			if tc.status == 200 && out.Header().Get("Cache-Control") != "no-store" {
				t.Fatal("cacheable authorization")
			}
			if tc.status == 400 && s.calls != 0 {
				t.Fatal("invalid request called service")
			}
		})
	}
}

func (s *stub) Reauthorize(ctx context.Context, id string, _ productrun.ReauthorizationRequest) (productrun.Snapshot, error) {
	return s.ByID(ctx, id)
}

func TestReauthorizationRequests(t *testing.T) {
	var payload map[string]json.RawMessage
	if err := json.Unmarshal([]byte(body()), &payload); err != nil {
		t.Fatal(err)
	}
	delete(payload, "devices")
	raw, _ := json.Marshal(payload)
	valid := string(raw)
	root := url.PathEscape(filepath.Join(t.TempDir(), "products"))
	path := "/product-runs/" + testID + "/authorization/reauthorize"
	for _, tc := range []struct {
		name, body, path, root string
		status                 int
	}{
		{"valid", valid, path, root, 200}, {"root required", valid, path, "", 400},
		{"query", valid, path + "?x=1", root, 400}, {"empty", `{}`, path, root, 400},
		{"unknown", strings.TrimSuffix(valid, "}") + `,"devices":[]}`, path, root, 400},
		{"duplicate", strings.TrimSuffix(valid, "}") + `,"requestId":"` + testID + `"}`, path, root, 400},
		{"null authorization", strings.Replace(valid, string(payload["authorization"]), "null", 1), path, root, 400},
		{"wrong field type", strings.Replace(valid, `"lease":"lease"`, `"lease":null`, 1), path, root, 400},
		{"oversize", strings.Repeat(" ", constants.ProductAuthorizationMutationMaxBytes+1), path, root, 413},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &stub{}
			out := call(router(s), "POST", tc.path, tc.body, tc.root)
			if out.Code != tc.status {
				t.Fatal(out.Code, out.Body.String())
			}
			if tc.status == 200 && out.Header().Get("Cache-Control") != "no-store" {
				t.Fatal("missing no-store")
			}
			if tc.status != 200 && s.calls != 0 {
				t.Fatal("invalid request reached service")
			}
		})
	}
	for _, tc := range []struct {
		err    error
		status int
	}{{xerror.ErrExecutionControlState, 409}, {xerror.ErrProductSessionUnavailable, 409}, {xerror.ErrProductSessionBusy, 409}, {xerror.ErrProductRunConflict, 409}, {xerror.ErrExecutionNotFound, 404}, {xerror.ErrExecutionLeaseInvalid, 422}, {xerror.ErrProductRunUnavailable, 503}} {
		out := call(router(&stub{err: tc.err}), "POST", path, valid, root)
		if out.Code != tc.status {
			t.Fatal(out.Code, tc.err)
		}
	}
}
