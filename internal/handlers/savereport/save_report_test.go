package savereport

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/A2MaTex/a2matex-runtime/internal/handlers/registry"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
	xerror "github.com/A2MaTex/a2matex-runtime/pkg/x-error"
)

func TestReportHandlerValuesAndLimits(t *testing.T) {
	for _, tc := range []struct {
		name, kind, raw string
		valid           bool
	}{
		{"Unicode", "string", `"Tiếng Việt 📷"`, true}, {"empty", "string", `""`, true},
		{"zero", "number", `0`, true}, {"negative zero", "number", `-0`, true},
		{"fraction", "number", `1.5`, true}, {"false", "boolean", `false`, true},
		{"null", "string", `null`, false}, {"array", "string", `[]`, false},
		{"wrong type", "number", `"PRIVATE"`, false}, {"Unicode invalid", "string", `"\ud800"`, false},
		{"exact limit", "string", `"` + strings.Repeat("x", constants.ReportMaxBytes-len(`{"Result":""}`)) + `"`, true},
		{"too large", "string", `"` + strings.Repeat("x", constants.ReportMaxBytes) + `"`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			calls := 0
			call := registry.Invocation{
				Config: map[string]json.RawMessage{"fields": json.RawMessage(`[{"name":"Result","type":"` + tc.kind + `","inputKey":"value1"}]`)},
				Inputs: map[string]json.RawMessage{"value1": json.RawMessage(tc.raw)},
				StageReport: func(_ context.Context, raw json.RawMessage) error {
					calls++
					var got map[string]json.RawMessage
					if json.Unmarshal(raw, &got) != nil || len(got) != 1 || len(raw) > constants.ReportMaxBytes {
						t.Fatal("invalid report stage")
					}
					if tc.name == "negative zero" && string(got["Result"]) != "-0" {
						t.Fatal("negative zero changed")
					}
					return nil
				},
			}
			out, err := Invoke(ctx, call)
			if tc.valid {
				if err != nil || out == nil || len(out) != 0 || calls != 1 {
					t.Fatal(out, err, calls)
				}
			} else {
				var failure xerror.CommandError
				if out != nil || calls != 0 || !errors.As(err, &failure) || failure.Code != constants.CommandInputUnsupported || failure.Retryable || strings.Contains(err.Error(), "PRIVATE") {
					t.Fatal(out, err, calls)
				}
				if tc.name == "too large" && failure.Message != "Report exceeds the size limit" {
					t.Fatal(failure)
				}
			}
		})
	}
}

func TestReportHandlerGuards(t *testing.T) {
	for _, mode := range []string{"missing input", "extra input", "config", "missing stage", "cancel", "stage error"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			calls := 0
			call := registry.Invocation{Config: map[string]json.RawMessage{"fields": json.RawMessage(`[{"name":"Result","type":"boolean","inputKey":"v"}]`)}, Inputs: map[string]json.RawMessage{"v": json.RawMessage(`false`)}, StageReport: func(context.Context, json.RawMessage) error { calls++; return context.Canceled }}
			switch mode {
			case "missing input":
				delete(call.Inputs, "v")
			case "extra input":
				call.Inputs["extra"] = json.RawMessage(`true`)
			case "config":
				call.Config["other"] = json.RawMessage(`true`)
			case "missing stage":
				call.StageReport = nil
			case "cancel":
				cancel()
			}
			out, err := Invoke(ctx, call)
			if out != nil || err == nil || (mode != "stage error" && calls != 0) {
				t.Fatal(out, err, calls)
			}
			if (mode == "cancel" || mode == "stage error") && !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
		})
	}
}
