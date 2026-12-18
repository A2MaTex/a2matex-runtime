package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/A2MaTex/a2matex-runtime/internal/execution"
	validationservice "github.com/A2MaTex/a2matex-runtime/internal/validation/service"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
)

func reportHTTPPage(t *testing.T, f *snapshotFixture, kind, id, query string, status int) execution.ReportPage {
	t.Helper()
	req := httptest.NewRequest("GET", "/api/v1/"+kind+"/"+id+"/reports"+query, nil)
	req.Header.Set("Authorization", "Bearer "+f.token)
	out := httptest.NewRecorder()
	f.router.ServeHTTP(out, req)
	if out.Code != status || out.Header().Get("Cache-Control") != "no-store" {
		t.Fatal(out.Code, out.Body.String())
	}
	var page execution.ReportPage
	if status == 200 {
		if err := json.Unmarshal(out.Body.Bytes(), &page); err != nil || page.Columns == nil || page.Devices == nil {
			t.Fatal(err, out.Body.String())
		}
	}
	return page
}

func TestReportHTTPCompiledExecutionAndActiveRefresh(t *testing.T) {
	f := multiDeviceStart(t, 2)
	raw, err := os.ReadFile("../../examples/t47/compile-workflow.json")
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/workflow-compilation", bytes.NewReader(raw))
	req.Header.Set("Authorization", "Bearer "+f.token)
	req.Header.Set("Content-Type", "application/json")
	out := httptest.NewRecorder()
	f.router.ServeHTTP(out, req)
	var compiled validationservice.CompilationResult
	if err := json.Unmarshal(out.Body.Bytes(), &compiled); err != nil || out.Code != 200 || compiled.Validation.Status != "VALID" {
		t.Fatal(out.Code, out.Body.String(), err)
	}
	f.request.RuntimeIR = compiled.RuntimeIR
	for i := range f.request.Devices {
		f.request.Devices[i].Inputs = json.RawMessage(fmt.Sprintf(`{"productName":"PRIVATE device-%d","duration":0,"passed":false}`, i))
	}
	created := f.post(t, t.Context(), f.request, 201)
	for range 2 {
		select {
		case <-f.entered:
		case <-time.After(time.Second):
			t.Fatal("workers did not reach Delay")
		}
	}
	id := created.RunGroup.ID
	before := reportHTTPPage(t, f.snapshotFixture, "runs", id, "?limit=1", 200)
	if len(before.Columns) != 6 || len(before.Devices) != 1 || before.Devices[0].Report != nil || before.NextAfterOrdinal == nil || *before.NextAfterOrdinal != 0 {
		t.Fatal("schema/no-report before save", before)
	}
	close(f.resume)
	f.settled(t, id, constants.ExecutionSucceeded)
	for i := range 2 {
		query := "?limit=1"
		if i == 1 {
			query = "?afterOrdinal=0&limit=1"
		}
		page := reportHTTPPage(t, f.snapshotFixture, "runs", id, query, 200)
		if len(page.Devices) != 1 || page.Devices[0].DeviceExecutionID != created.DeviceExecutions[i].ID || page.Devices[0].Report == nil || page.Status != constants.ExecutionSucceeded {
			t.Fatal("wrong report page")
		}
		var values map[string]any
		if err := json.Unmarshal(page.Devices[0].Report.Values, &values); err != nil {
			t.Fatal(err)
		}
		if values["Product"] != fmt.Sprintf("PRIVATE device-%d", i) || values["Passed"] != false {
			t.Fatal("report values or device pairing changed")
		}
		if (i == 0) != (page.NextAfterOrdinal != nil) {
			t.Fatal("wrong page continuation")
		}
	}
	reportHTTPPage(t, f.snapshotFixture, "product-runs", id, "", 404)
	if page := reportHTTPPage(t, f.snapshotFixture, "runs", id, "?afterOrdinal=1", 200); len(page.Devices) != 0 || page.NextAfterOrdinal != nil {
		t.Fatal("empty last page")
	}
	snap, err := f.repo.SnapshotByID(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	events, err := f.repo.ReplayEvents(t.Context(), 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range []any{snap, events} {
		wire, _ := json.Marshal(v)
		if strings.Contains(string(wire), "PRIVATE") {
			t.Fatal("report escaped dedicated read")
		}
	}
	if strings.Contains(f.logs.String(), "PRIVATE") {
		t.Fatal("report values logged")
	}
}
