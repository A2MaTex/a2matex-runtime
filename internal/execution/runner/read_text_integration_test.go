package runner

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/A2MaTex/a2matex-runtime/internal/execution/ir"
	"github.com/A2MaTex/a2matex-runtime/internal/execution/variables"
	"github.com/A2MaTex/a2matex-runtime/internal/handlers/inputtext"
	"github.com/A2MaTex/a2matex-runtime/internal/handlers/readtext"
	"github.com/A2MaTex/a2matex-runtime/internal/handlers/registry"
	"github.com/A2MaTex/a2matex-runtime/internal/handlers/setvariable"
	"github.com/A2MaTex/a2matex-runtime/internal/platform/adb"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
)

type readQueryFunc func(context.Context, string, string) (adb.ElementQueryResult, error)

func (f readQueryFunc) QueryElement(ctx context.Context, serial, id string) (adb.ElementQueryResult, error) {
	return f(ctx, serial, id)
}

type textDispatchFunc func(context.Context, string, adb.DeviceCommand) error

func (f textDispatchFunc) Dispatch(ctx context.Context, serial string, c adb.DeviceCommand) error {
	return f(ctx, serial, c)
}

func TestReadTextCommittedOutputBindings(t *testing.T) {
	for _, tc := range []struct {
		name, text string
		oversized  bool
	}{
		{"text", " 1250 & gold ", false}, {"Vietnamese", "Sơn Tùng MTP", false}, {"empty", "", false}, {"oversized", strings.Repeat("x", constants.MaxEventBytes), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			doc := document(t)
			doc.MinimumRuntimeVersion = "0.3.0"
			doc.RequiredCapabilities = []string{"android.device.control"}
			read := doc.Nodes[1]
			read.ID = "read"
			read.Type = "android.read_text"
			read.RuntimeHandler = read.Type
			read.Inputs = ir.Object{"selector_id": json.RawMessage(`{"source":"LITERAL","value":"com.example:id/balance"}`)}
			consumer := doc.Nodes[2]
			consumer.Type = "android.input_text"
			consumer.RuntimeHandler = consumer.Type
			consumer.Inputs = ir.Object{"text": json.RawMessage(`{"source":"NODE_OUTPUT","nodeId":"read","field":"text"}`)}
			setter := consumer
			setter.ID = "save"
			setter.Type = "flow.set_variable"
			setter.RuntimeHandler = setter.Type
			setter.Config = ir.Object{"scope": json.RawMessage(`"FLOW"`), "name": json.RawMessage(`"capturedText"`)}
			setter.Inputs = ir.Object{"value": json.RawMessage(`{"source":"NODE_OUTPUT","nodeId":"read","field":"text"}`)}
			doc.Nodes = []ir.Node{doc.Nodes[0], read, consumer, setter, doc.Nodes[3]}
			doc.Edges = []ir.Edge{
				{ID: "e1", SourceNodeID: "start", SourcePort: "success", TargetNodeID: "read"},
				{ID: "e2", SourceNodeID: "read", SourcePort: "success", TargetNodeID: "consumer"},
				{ID: "e3", SourceNodeID: "consumer", SourcePort: "success", TargetNodeID: "save"},
				{ID: "e4", SourceNodeID: "save", SourcePort: "success", TargetNodeID: "end"},
			}
			queries, dispatches := 0, 0
			reader := readtext.NewReadText(readQueryFunc(func(context.Context, string, string) (adb.ElementQueryResult, error) {
				queries++
				return adb.ElementQueryResult{VisibleMatches: 1, Text: tc.text}, nil
			}))
			input := inputtext.NewInputText(textDispatchFunc(func(_ context.Context, _ string, c adb.DeviceCommand) error {
				dispatches++
				command, ok := c.(adb.InputTextCommand)
				if !ok || command.Text != tc.text {
					t.Fatalf("wrong command: %+v", c)
				}
				return nil
			}))
			var f *integration
			consume := func(ctx context.Context, call registry.Invocation) (map[string]any, error) {
				committed := rows(t, f, 0)
				if len(committed) != 3 || committed[1].Status != constants.ExecutionSucceeded {
					t.Fatalf("consumer before Read commit: %+v", committed)
				}
				var out map[string]string
				json.Unmarshal(committed[1].Output, &out)
				if out["text"] != tc.text {
					t.Fatal("committed text changed")
				}
				return input.Invoke(ctx, call)
			}
			f = integrationFixture(t, doc, []string{"1"}, nil, nil,
				registry.Registration{Type: read.Type, RuntimeHandler: read.Type, Run: reader.Invoke},
				registry.Registration{Type: consumer.Type, RuntimeHandler: consumer.Type, Run: consume},
				registry.Registration{Type: setter.Type, RuntimeHandler: setter.Type, Run: setvariable.Invoke})
			req := f.requests[0]
			ram, err := variables.New(req.RunGroupID, []string{req.DeviceExecutionID})
			if err != nil {
				t.Fatal(err)
			}
			defer ram.Close(context.Background())
			req.VariableStore = ram
			result, err := f.runner.Run(t.Context(), req)
			if err != nil {
				t.Fatal(err)
			}
			attempts := rows(t, f, 0)
			if queries != 1 {
				t.Fatal("capture repeated")
			}
			if tc.oversized {
				if result.DeviceStatus != constants.ExecutionFailed || len(attempts) != 2 || dispatches != 0 || result.TerminalError == nil || result.TerminalError.Code != constants.NodeOutputInvalid {
					t.Fatalf("%+v %+v", result, attempts)
				}
				return
			}
			if result.DeviceStatus != constants.ExecutionSucceeded || len(attempts) != 5 {
				t.Fatalf("%+v %+v", result, attempts)
			}
			if (tc.text != "" && dispatches != 1) || (tc.text == "" && dispatches != 0) {
				t.Fatal("incorrect text dispatch count")
			}
			value, found, err := ram.Get(t.Context(), req.DeviceExecutionID, constants.VariableScopeFlow, "capturedText")
			var saved string
			json.Unmarshal(value, &saved)
			if err != nil || !found || saved != tc.text {
				t.Fatalf("saved %s %v %v", value, found, err)
			}
		})
	}
}
