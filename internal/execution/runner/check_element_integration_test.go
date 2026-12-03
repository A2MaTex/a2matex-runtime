package runner

import (
	"context"
	"encoding/json"
	"os"
	"testing"

	"github.com/A2MaTex/a2matex-runtime/internal/execution/ir"
	"github.com/A2MaTex/a2matex-runtime/internal/execution/variables"
	"github.com/A2MaTex/a2matex-runtime/internal/handlers/checkelement"
	"github.com/A2MaTex/a2matex-runtime/internal/handlers/registry"
	"github.com/A2MaTex/a2matex-runtime/internal/handlers/setvariable"
	"github.com/A2MaTex/a2matex-runtime/internal/platform/adb"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
)

func TestCheckElementCommittedSwitchAndSingleAttempt(t *testing.T) {
	for _, exists := range []bool{false, true} {
		t.Run(map[bool]string{false: "absent", true: "appears_after_two_probes"}[exists], func(t *testing.T) {
			data, err := os.ReadFile("../../validation/testdata/check-element-parity.json")
			if err != nil {
				t.Fatal(err)
			}
			var fixture struct{ RuntimeIR ir.Document }
			if err := json.Unmarshal(data, &fixture); err != nil {
				t.Fatal(err)
			}
			doc := &fixture.RuntimeIR
			doc.InputSchema = document(t).InputSchema
			if exists {
				doc.Nodes[1].Inputs["waitMs"] = json.RawMessage(`{"source":"LITERAL","value":10000}`)
			}
			for _, name := range []string{"found", "missing"} {
				node := doc.Nodes[0]
				node.ID = name
				node.Type = "flow.set_variable"
				node.RuntimeHandler = node.Type
				node.Config = ir.Object{"scope": json.RawMessage(`"FLOW"`), "name": json.RawMessage(`"elementFound"`)}
				value := `false`
				if name == "found" {
					value = `true`
				}
				node.Inputs = ir.Object{"value": json.RawMessage(`{"source":"LITERAL","value":` + value + `}`)}
				doc.Nodes = append(doc.Nodes, node)
			}
			doc.Edges[2].TargetNodeID = "found"
			doc.Edges[3].TargetNodeID = "missing"
			doc.Edges = append(doc.Edges, ir.Edge{ID: "e5", SourceNodeID: "found", SourcePort: "success", TargetNodeID: "end"}, ir.Edge{ID: "e6", SourceNodeID: "missing", SourcePort: "success", TargetNodeID: "end"})
			calls := 0
			var f *integration
			checker := checkelement.NewCheckElement(readQueryFunc(func(context.Context, string, string) (adb.ElementQueryResult, error) {
				calls++
				attempts := rows(t, f, 0)
				if len(attempts) != 2 || attempts[1].NodeID != "check" || attempts[1].Status != constants.ExecutionRunning {
					t.Fatalf("per-probe attempts: %+v", attempts)
				}
				if exists && calls == 2 {
					return adb.ElementQueryResult{VisibleMatches: 2}, nil
				}
				return adb.ElementQueryResult{}, nil
			}))
			f = integrationFixture(t, doc, []string{"1"}, nil, nil,
				registry.Registration{Type: "android.check_element", RuntimeHandler: "android.check_element", Run: checker.Invoke},
				registry.Registration{Type: "flow.set_variable", RuntimeHandler: "flow.set_variable", Run: setvariable.Invoke})
			req := f.requests[0]
			ram, err := variables.New(req.RunGroupID, []string{req.DeviceExecutionID})
			if err != nil {
				t.Fatal(err)
			}
			defer ram.Close(context.Background())
			req.VariableStore = ram
			result, err := f.runner.Run(t.Context(), req)
			attempts := rows(t, f, 0)
			expectedCalls := 1
			branch := "missing"
			if exists {
				expectedCalls = 2
				branch = "found"
			}
			if err != nil || result.DeviceStatus != constants.ExecutionSucceeded || calls != expectedCalls || len(attempts) != 5 || attempts[3].NodeID != branch {
				t.Fatalf("%+v %v calls=%d attempts=%+v", result, err, calls, attempts)
			}
			var output map[string]bool
			json.Unmarshal(attempts[1].Output, &output)
			if attempts[1].Status != constants.ExecutionSucceeded || len(output) != 1 || output["exists"] != exists {
				t.Fatalf("%+v", attempts[1])
			}
			saved, found, err := ram.Get(t.Context(), req.DeviceExecutionID, constants.VariableScopeFlow, "elementFound")
			if err != nil || !found || string(saved) != map[bool]string{false: "false", true: "true"}[exists] {
				t.Fatalf("saved %s %v %v", saved, found, err)
			}
			events, err := f.repo.ReplayEvents(t.Context(), 0, 100)
			if err != nil {
				t.Fatal(err)
			}
			checkEvents := 0
			for _, event := range events.Events {
				if event.NodeID == "check" {
					checkEvents++
					if event.Type != constants.EventAttemptStateChanged {
						t.Fatalf("unexpected probe event: %+v", event)
					}
				}
			}
			if checkEvents != 2 {
				t.Fatalf("%d Check events; want ordinary begin/finish only", checkEvents)
			}
		})
	}
}
