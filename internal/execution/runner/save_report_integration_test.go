package runner

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/A2MaTex/a2matex-runtime/internal/execution"
	"github.com/A2MaTex/a2matex-runtime/internal/execution/bindings"
	"github.com/A2MaTex/a2matex-runtime/internal/execution/ir"
	"github.com/A2MaTex/a2matex-runtime/internal/execution/variables"
	"github.com/A2MaTex/a2matex-runtime/internal/handlers/registry"
	"github.com/A2MaTex/a2matex-runtime/internal/handlers/savereport"
	"github.com/A2MaTex/a2matex-runtime/internal/handlers/setvariable"
	"github.com/A2MaTex/a2matex-runtime/internal/platform/sqlitestore"
	validationservice "github.com/A2MaTex/a2matex-runtime/internal/validation/service"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
)

func compiledReportExample(t *testing.T) *ir.Document {
	t.Helper()
	raw, err := os.ReadFile("../../../examples/t47/compile-workflow.json")
	if err != nil {
		t.Fatal(err)
	}
	var input struct{ EditorGraph, InputSchema json.RawMessage }
	if err := json.Unmarshal(raw, &input); err != nil {
		t.Fatal(err)
	}
	catalog, _, _ := components(t, nil)
	compiled, err := validationservice.New(catalog).Compile(input.EditorGraph, input.InputSchema)
	if err != nil || compiled.Validation.Status != "VALID" {
		t.Fatal(compiled.Validation, err)
	}
	var doc ir.Document
	if err := json.Unmarshal(compiled.RuntimeIR, &doc); err != nil {
		t.Fatal(err)
	}
	return &doc
}

func reportRegistrations() []registry.Registration {
	return []registry.Registration{
		{Type: constants.SaveReportNodeType, RuntimeHandler: constants.SaveReportNodeType, Run: savereport.Invoke},
		{Type: constants.SetVariableNodeType, RuntimeHandler: constants.SetVariableNodeType, Run: setvariable.Invoke},
	}
}

func TestSaveReportCompiledWorkflowDevicesAndDurability(t *testing.T) {
	doc := compiledReportExample(t)
	inputs := []string{`{"productName":"PRIVATE Việt 📷","duration":0,"passed":false}`, `{"productName":"PRIVATE second","duration":1,"passed":true}`}
	root := t.TempDir()
	t.Setenv("XDG_STATE_HOME", root)
	t.Setenv("LOCALAPPDATA", root)
	store := sqlitestore.New()
	if err := store.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Shutdown(context.Background()); err != nil {
			t.Error(err)
		}
	})
	f := initializeIntegration(t, doc, inputs, nil, nil, store, reportRegistrations()...)
	ids := []string{f.requests[0].DeviceExecutionID, f.requests[1].DeviceExecutionID}
	ram, err := variables.New(f.requests[0].RunGroupID, ids)
	if err != nil {
		t.Fatal(err)
	}
	defer ram.Close(context.Background())
	var wg sync.WaitGroup
	for i, req := range f.requests {
		wg.Add(1)
		go func(i int, req Request) {
			defer wg.Done()
			req.VariableStore = ram
			req.Variables = bindings.VariableView{RunGroupID: req.RunGroupID, DeviceExecutionID: req.DeviceExecutionID, Lookup: func(ctx context.Context, scope constants.VariableScope, name string) (json.RawMessage, bool, error) {
				return ram.Get(ctx, req.DeviceExecutionID, scope, name)
			}}
			got, err := f.runner.Run(t.Context(), req)
			if err != nil || got.DeviceStatus != constants.ExecutionSucceeded {
				t.Errorf("device %d: %+v %v", i, got, err)
			}
		}(i, req)
	}
	wg.Wait()
	for i, req := range f.requests {
		var raw []byte
		var sequence int64
		if err := f.store.DB().QueryRowContext(t.Context(), "SELECT report_values_json,report_sequence FROM device_executions WHERE id=?", req.DeviceExecutionID).Scan(&raw, &sequence); err != nil {
			t.Fatal(err)
		}
		var values map[string]any
		if json.Unmarshal(raw, &values) != nil || len(values) != 6 || values["Shared ready"] != true || values["Label"] != "Report demo" || sequence != 5 {
			t.Fatal("wrong complete report", sequence)
		}
		want := "PRIVATE Việt 📷"
		if i == 1 {
			want = "PRIVATE second"
		}
		if values["Product"] != want || values["Flow label"] != want || values["Passed"] != (i == 1) || values["Duration"] != float64(i) {
			t.Fatal("bindings or device scope changed")
		}
		for _, row := range rows(t, f, i) {
			if row.NodeID == "save" && string(row.Output) != "{}" {
				t.Fatal("report entered ordinary output")
			}
		}
	}
	page, err := f.repo.ReplayEvents(t.Context(), 0, constants.MaxEventPageSize)
	if err != nil {
		t.Fatal(err)
	}
	wire, _ := json.Marshal(page)
	if strings.Contains(string(wire), "PRIVATE") {
		t.Fatal("report leaked into events")
	}
	snapshot, err := f.repo.SnapshotByID(t.Context(), f.requests[0].RunGroupID)
	if err != nil {
		t.Fatal(err)
	}
	wire, _ = json.Marshal(snapshot)
	if strings.Contains(string(wire), "PRIVATE") {
		t.Fatal("report leaked into snapshot")
	}
	if err := f.store.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
	store = sqlitestore.New()
	if err := store.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	f.store = store
	var count int
	if err := f.store.DB().QueryRowContext(t.Context(), "SELECT count(*) FROM device_executions WHERE report_values_json IS NOT NULL").Scan(&count); err != nil || count != 2 {
		t.Fatal(count, err)
	}
}

func TestSaveReportLoopPauseAndAuthority(t *testing.T) {
	for _, stop := range []string{"complete", "before begin", "before invoke"} {
		t.Run(stop, func(t *testing.T) {
			doc := loopDocument(t)
			doc.MinimumRuntimeVersion = "0.4.0"
			save := doc.Nodes[1]
			save.ID, save.Type, save.RuntimeHandler = "save", constants.SaveReportNodeType, constants.SaveReportNodeType
			save.Config = ir.Object{"fields": json.RawMessage(`[{"name":"Result","type":"string","inputKey":"v"}]`)}
			save.Inputs = ir.Object{"v": json.RawMessage(`{"source":"LITERAL","value":"PRIVATE loop"}`)}
			// Repeated values still advance report sequence/time; only Delay's output
			// changes to terminate the existing controlled Switch loop.
			doc.Nodes = append(doc.Nodes[:2], append([]ir.Node{save}, doc.Nodes[2:]...)...)
			doc.Edges[1].TargetNodeID = "save"
			doc.Edges = append(doc.Edges, ir.Edge{ID: "save-next", SourceNodeID: "save", SourcePort: "success", TargetNodeID: "consumer"})
			visits, parked := 0, false
			f := integrationFixture(t, doc, []string{"0"}, func(context.Context, registry.Invocation) (map[string]any, error) {
				visits++
				return map[string]any{"durationMs": visits}, nil
			}, nil,
				registry.Registration{Type: save.Type, RuntimeHandler: save.Type, Run: func(ctx context.Context, call registry.Invocation) (map[string]any, error) {
					out, err := savereport.Invoke(ctx, call)
					parked = visits == 1
					return out, err
				}})
			req := f.requests[0]
			req.State = &Continuation{}
			defer req.State.Close()
			req.Permission = func(context.Context, int64, execution.Boundary) (bool, error) { return !parked, nil }
			got, err := f.runner.Run(t.Context(), req)
			if err != nil || !got.Parked {
				t.Fatal(got, err)
			}
			var firstSeq, firstTime int64
			if err := f.store.DB().QueryRowContext(t.Context(), "SELECT report_sequence,report_updated_at FROM device_executions WHERE id=?", req.DeviceExecutionID).Scan(&firstSeq, &firstTime); err != nil {
				t.Fatal(err)
			}
			parked = false
			if stop == "before begin" {
				req.BeforeBegin = func(context.Context, int64) (bool, error) { return false, nil }
			}
			if stop == "before invoke" {
				req.BeforeInvoke = func(context.Context, int64) error { return context.Canceled }
			}
			got, err = f.runner.Run(t.Context(), req)
			var sequence, updated int64
			if readErr := f.store.DB().QueryRowContext(t.Context(), "SELECT report_sequence,report_updated_at FROM device_executions WHERE id=?", req.DeviceExecutionID).Scan(&sequence, &updated); readErr != nil {
				t.Fatal(readErr)
			}
			if stop == "complete" {
				if err != nil || got.DeviceStatus != constants.ExecutionSucceeded || visits != 6 || sequence <= firstSeq || updated < firstTime {
					t.Fatal(got, err, visits, sequence)
				}
				if len(req.State.Values.CommittedOutputs) > len(doc.Nodes) {
					t.Fatal("unbounded report history")
				}
			} else if sequence != firstSeq || updated != firstTime || visits != 1 {
				t.Fatal("authority stop changed report")
			}
			if stop == "before begin" && (err != nil || !got.Parked) {
				t.Fatal(got, err)
			}
			if stop == "before invoke" && err == nil {
				t.Fatal("authority failure ignored")
			}
		})
	}
}

func TestVariableOperationExamplesAndLoopPause(t *testing.T) {
	for _, tc := range []struct {
		file, input, want string
		increments        int
	}{
		{"compile-workflow.json", `{"numericText":"12.5"}`, `{"Iteration":4,"Amount":12.5,"Message":"Iteration 4 ready"}`, 0},
		{"compile-loop.json", `{}`, `{"Iteration":5}`, 4},
		{"compile-failure.json", `{}`, `{"Score":7}`, 0},
	} {
		t.Run(tc.file, func(t *testing.T) {
			raw, err := os.ReadFile("../../../examples/t55/" + tc.file)
			if err != nil {
				t.Fatal(err)
			}
			var input struct{ EditorGraph, InputSchema json.RawMessage }
			if err := json.Unmarshal(raw, &input); err != nil {
				t.Fatal(err)
			}
			catalog, _, _ := components(t, nil)
			compiled, err := validationservice.New(catalog).Compile(input.EditorGraph, input.InputSchema)
			if err != nil || compiled.Validation.Status != "VALID" {
				t.Fatal(compiled.Validation, err)
			}
			var doc ir.Document
			if err := json.Unmarshal(compiled.RuntimeIR, &doc); err != nil {
				t.Fatal(err)
			}
			parked, calculateCalls := false, 0
			registrations := reportRegistrations()
			registrations[1].Run = func(ctx context.Context, call registry.Invocation) (map[string]any, error) {
				out, err := setvariable.Invoke(ctx, call)
				if string(call.Config["operation"]) == `"CALCULATE"` && tc.increments > 0 {
					calculateCalls++
					if calculateCalls == 1 {
						parked = true
					}
				}
				return out, err
			}
			f := integrationFixture(t, &doc, []string{tc.input}, nil, nil, registrations...)
			req := f.requests[0]
			ram, err := variables.New(req.RunGroupID, []string{req.DeviceExecutionID})
			if err != nil {
				t.Fatal(err)
			}
			defer ram.Close(context.Background())
			req.VariableStore = ram
			req.Variables = bindings.VariableView{RunGroupID: req.RunGroupID, DeviceExecutionID: req.DeviceExecutionID, Lookup: func(ctx context.Context, scope constants.VariableScope, name string) (json.RawMessage, bool, error) {
				return ram.Get(ctx, req.DeviceExecutionID, scope, name)
			}}
			req.State = &Continuation{}
			defer req.State.Close()
			req.Permission = func(context.Context, int64, execution.Boundary) (bool, error) { return !parked, nil }
			got, err := f.runner.Run(t.Context(), req)
			if tc.increments > 0 {
				if err != nil || !got.Parked || calculateCalls != 1 {
					t.Fatal("did not pause after first confirmed increment", got, err, calculateCalls)
				}
				value, found, err := ram.Get(t.Context(), req.DeviceExecutionID, constants.VariableScopeFlow, "iteration")
				if err != nil || !found || string(value) != "2" {
					t.Fatal(string(value), found, err)
				}
				parked = false
				got, err = f.runner.Run(t.Context(), req)
			}
			if err != nil || got.DeviceStatus != constants.ExecutionSucceeded || calculateCalls != tc.increments {
				t.Fatal(got, err, calculateCalls)
			}
			if len(req.State.Values.CommittedOutputs) > len(doc.Nodes) {
				t.Fatal("outputs grew with loop visits")
			}
			var rawReport []byte
			if err := f.store.DB().QueryRowContext(t.Context(), "SELECT report_values_json FROM device_executions WHERE id=?", req.DeviceExecutionID).Scan(&rawReport); err != nil {
				t.Fatal(err)
			}
			var report, want map[string]any
			if err := json.Unmarshal(rawReport, &report); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal([]byte(tc.want), &want); err != nil {
				t.Fatal(err)
			}
			a, _ := json.Marshal(report)
			b, _ := json.Marshal(want)
			if string(a) != string(b) {
				t.Fatal("wrong report", string(a), string(b))
			}
			for _, row := range rows(t, f, 0) {
				if row.Status == constants.ExecutionSucceeded && string(row.Output) != "{}" && row.NodeID != "condition" {
					t.Fatal("variable leaked in attempt output")
				}
			}
			page, err := f.repo.ReplayEvents(t.Context(), 0, constants.MaxEventPageSize)
			if err != nil {
				t.Fatal(err)
			}
			wire, err := json.Marshal(page)
			if err != nil || strings.Contains(string(wire), "Iteration 4 ready") {
				t.Fatal("candidate leaked into events", err)
			}
		})
	}
}
