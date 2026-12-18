package services

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"testing"

	"github.com/A2MaTex/a2matex-runtime/internal/execution"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
	xerror "github.com/A2MaTex/a2matex-runtime/pkg/x-error"
)

type reportReadFunc func(context.Context, execution.ReportQuery) (execution.StoredReportPage, error)

func (f reportReadFunc) ReadReportPage(ctx context.Context, q execution.ReportQuery) (execution.StoredReportPage, error) {
	return f(ctx, q)
}

func TestReportReadValidationAndScalarProjection(t *testing.T) {
	for _, mode := range []string{"valid", "no schema", "no save", "empty schema", "null schema", "empty columns", "invalid key Unicode", "wrong type", "missing field", "oversize", "sequence", "time", "unrepresentable time", "report without schema", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			schema := json.RawMessage(`[{"name":"__proto__","type":"string"},{"name":"Count","type":"number"},{"name":"OK","type":"boolean"}]`)
			saved := &execution.DeviceReport{Values: json.RawMessage(`{"__proto__":"Việt 📷","Count":-0,"OK":false}`), Sequence: 1, UpdatedAt: 1000}
			stored := execution.StoredReportPage{Status: constants.ExecutionFailed, Schema: schema, Devices: []execution.StoredDeviceReport{{ID: "device", ADBSerial: "emulator-5554", Status: constants.ExecutionFailed, CreatedAt: 1000, Report: saved}}}
			switch mode {
			case "no schema":
				stored.Schema = nil
				stored.Devices[0].Report = nil
			case "no save":
				stored.Devices[0].Report = nil
			case "empty schema":
				stored.Schema = json.RawMessage{}
			case "null schema":
				stored.Schema = json.RawMessage(`null`)
			case "empty columns":
				stored.Schema = json.RawMessage(`[]`)
			case "invalid key Unicode":
				stored.Schema = json.RawMessage(`[{"name":"�","type":"string"}]`)
				saved.Values = json.RawMessage(`{"\ud800":"PRIVATE"}`)
			case "wrong type":
				saved.Values = json.RawMessage(`{"__proto__":"PRIVATE","Count":"1","OK":false}`)
			case "missing field":
				saved.Values = json.RawMessage(`{"__proto__":"PRIVATE"}`)
			case "oversize":
				saved.Values = json.RawMessage(strings.Repeat(" ", constants.ReportMaxBytes+1))
			case "sequence":
				saved.Sequence = 0
			case "time":
				saved.UpdatedAt = 999
			case "unrepresentable time":
				saved.UpdatedAt = math.MaxInt64
			case "report without schema":
				stored.Schema = nil
			}
			s := NewReportService(reportReadFunc(func(context.Context, execution.ReportQuery) (execution.StoredReportPage, error) {
				if mode == "cancel" {
					cancel()
				}
				return stored, nil
			}))
			page, err := s.Reports(ctx, execution.ReportQuery{RunGroupID: "550e8400-e29b-41d4-a716-446655440002", Kind: constants.ExecutionKindDevelopment, AfterOrdinal: -1, Limit: 20})
			valid := mode == "valid" || mode == "no schema" || mode == "no save"
			if valid {
				if err != nil || page.Devices == nil || page.Columns == nil || len(page.Devices) != 1 {
					t.Fatal(page, err)
				}
				if mode == "valid" && (page.Devices[0].Report == nil || !strings.Contains(string(page.Devices[0].Report.Values), `"Count":-0`)) {
					t.Fatal("scalar changed")
				}
				if mode != "valid" && page.Devices[0].Report != nil {
					t.Fatal("invented report")
				}
				if mode == "no schema" && len(page.Columns) != 0 {
					t.Fatal("invented schema")
				}
			} else if mode == "cancel" {
				if !errors.Is(err, context.Canceled) {
					t.Fatal(err)
				}
			} else if !errors.Is(err, xerror.ErrExecutionPersistence) || strings.Contains(err.Error(), "PRIVATE") {
				t.Fatal(err)
			}
		})
	}
}
