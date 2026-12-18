package reports_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/A2MaTex/a2matex-runtime/internal/api/middleware"
	"github.com/A2MaTex/a2matex-runtime/internal/api/reports"
	"github.com/A2MaTex/a2matex-runtime/internal/auth"
	"github.com/A2MaTex/a2matex-runtime/internal/execution"
	reportmodel "github.com/A2MaTex/a2matex-runtime/internal/execution/report"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
	xerror "github.com/A2MaTex/a2matex-runtime/pkg/x-error"
	"github.com/gin-gonic/gin"
)

const groupID = "550e8400-e29b-41d4-a716-446655440002"

type readerFunc func(context.Context, execution.ReportQuery) (execution.ReportPage, error)

func (f readerFunc) Reports(ctx context.Context, q execution.ReportQuery) (execution.ReportPage, error) {
	return f(ctx, q)
}

func reportRouter(t *testing.T, source reports.Reader, logs io.Writer) (http.Handler, string) {
	t.Helper()
	gin.SetMode(gin.ReleaseMode)
	session, err := auth.NewSession()
	if err != nil {
		t.Fatal(err)
	}
	r := gin.New()
	r.Use(middleware.RequestLogging(slog.New(slog.NewJSONHandler(logs, nil))), middleware.CacheControl(), middleware.Authentication(session))
	h := reports.NewHandler(source)
	r.GET("/api/v1/runs/:runGroupId/reports", h.Development)
	r.GET("/api/v1/product-runs/:runGroupId/reports", h.Product)
	return r, session.ConnectionToken()
}

func TestReportHTTPQueriesAndExactProjection(t *testing.T) {
	for _, route := range []struct{ name, kind string }{{"runs", constants.ExecutionKindDevelopment}, {"product-runs", constants.ExecutionKindProduct}} {
		for _, q := range []struct {
			query string
			after int64
			limit int
		}{{"", -1, 20}, {"?afterOrdinal=0&limit=1", 0, 1}, {"?afterOrdinal=9223372036854775807&limit=100", 9223372036854775807, 100}, {"?limit=001", -1, 1}} {
			t.Run(route.name+q.query, func(t *testing.T) {
				var request *http.Request
				source := readerFunc(func(ctx context.Context, query execution.ReportQuery) (execution.ReportPage, error) {
					if ctx != request.Context() || query.RunGroupID != groupID || query.Kind != route.kind || query.AfterOrdinal != q.after || query.Limit != q.limit {
						t.Fatal(query)
					}
					return execution.ReportPage{RunGroupID: groupID, Status: "RUNNING", Columns: []reportmodel.Column{}, Devices: []execution.DeviceReportView{}}, nil
				})
				r, token := reportRouter(t, source, io.Discard)
				request = httptest.NewRequest("GET", "/api/v1/"+route.name+"/"+groupID+"/reports"+q.query, nil)
				if q.query == "" {
					request.Body = io.NopCloser(strings.NewReader(""))
					request.ContentLength = -1
				}
				request.Header.Set("Authorization", "Bearer "+token)
				out := httptest.NewRecorder()
				r.ServeHTTP(out, request)
				if out.Code != 200 || out.Header().Get("Cache-Control") != "no-store" || out.Body.String() != `{"runGroupId":"`+groupID+`","status":"RUNNING","columns":[],"devices":[],"nextAfterOrdinal":null}` {
					t.Fatal(out.Code, out.Body.String())
				}
			})
		}
	}
}

func TestReportHTTPRejectsInvalidRequests(t *testing.T) {
	for _, q := range []string{"limit=0", "limit=101", "limit=", "limit=-1", "limit=1.0", "limit=1&limit=2", "afterOrdinal=-1", "afterOrdinal=", "afterOrdinal=9223372036854775808", "afterOrdinal=%2B1", "afterOrdinal=+1", "afterOrdinal=١", "afterOrdinal=1&afterOrdinal=2", "kind=PRODUCT", "limit=%", "limit=1;afterOrdinal=0"} {
		t.Run(q, func(t *testing.T) {
			r, token := reportRouter(t, readerFunc(func(context.Context, execution.ReportQuery) (execution.ReportPage, error) {
				t.Fatal("invalid request reached reader")
				return execution.ReportPage{}, nil
			}), io.Discard)
			req := httptest.NewRequest("GET", "/api/v1/runs/"+groupID+"/reports?"+q, nil)
			req.Header.Set("Authorization", "Bearer "+token)
			out := httptest.NewRecorder()
			r.ServeHTTP(out, req)
			if out.Code != 400 {
				t.Fatal(out.Code, out.Body.String())
			}
		})
	}
	for _, mode := range []string{"auth", "ID", "body", "chunked"} {
		t.Run(mode, func(t *testing.T) {
			r, token := reportRouter(t, readerFunc(func(context.Context, execution.ReportQuery) (execution.ReportPage, error) {
				t.Fatal("invalid input reached read")
				return execution.ReportPage{}, nil
			}), io.Discard)
			req := httptest.NewRequest("GET", "/api/v1/runs/"+groupID+"/reports", nil)
			if mode != "auth" {
				req.Header.Set("Authorization", "Bearer "+token)
			}
			if mode == "ID" {
				req.URL.Path = strings.ReplaceAll(req.URL.Path, groupID, "invalid")
			}
			if mode == "body" || mode == "chunked" {
				req.Body = io.NopCloser(strings.NewReader("{}"))
				req.ContentLength = 2
				if mode == "chunked" {
					req.ContentLength = -1
				}
			}
			out := httptest.NewRecorder()
			r.ServeHTTP(out, req)
			want := 400
			if mode == "auth" {
				want = 401
			}
			if out.Code != want {
				t.Fatal(out.Code, out.Body.String())
			}
		})
	}
}

func TestReportHTTPErrorPrivacyAndContext(t *testing.T) {
	for _, tc := range []struct {
		name   string
		err    error
		status int
		code   string
	}{{"missing", xerror.ErrExecutionNotFound, 404, "RESOURCE_NOT_FOUND"}, {"store", xerror.ErrExecutionPersistence, 500, "PERSISTENCE_FAILED"}, {"unexpected", errors.New("PRIVATE"), 500, "INTERNAL_ERROR"}, {"cancel", context.Canceled, 500, "INTERNAL_ERROR"}} {
		t.Run(tc.name, func(t *testing.T) {
			var logs bytes.Buffer
			r, token := reportRouter(t, readerFunc(func(context.Context, execution.ReportQuery) (execution.ReportPage, error) {
				return execution.ReportPage{}, errors.Join(tc.err, errors.New("PRIVATE values/path"))
			}), &logs)
			req := httptest.NewRequest("GET", "/api/v1/runs/"+groupID+"/reports", nil)
			req.Header.Set("Authorization", "Bearer "+token)
			out := httptest.NewRecorder()
			r.ServeHTTP(out, req)
			if out.Code != tc.status || !strings.Contains(out.Body.String(), `"code":"`+tc.code+`"`) || strings.Contains(out.Body.String()+logs.String(), "PRIVATE") {
				t.Fatal(out.Code, out.Body.String(), logs.String())
			}
			var response map[string]json.RawMessage
			if json.Unmarshal(out.Body.Bytes(), &response) != nil || len(response) != 1 {
				t.Fatal("wrong error envelope")
			}
		})
	}
}
