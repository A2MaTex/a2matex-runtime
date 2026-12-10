package runner

import (
	"context"
	"encoding/json"
	"image"
	"os"
	"strings"
	"testing"

	"github.com/A2MaTex/a2matex-runtime/internal/execution"
	"github.com/A2MaTex/a2matex-runtime/internal/execution/ir"
	"github.com/A2MaTex/a2matex-runtime/internal/handlers/findelement"
	"github.com/A2MaTex/a2matex-runtime/internal/handlers/registry"
	"github.com/A2MaTex/a2matex-runtime/internal/handlers/tap"
	"github.com/A2MaTex/a2matex-runtime/internal/platform/adb"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
)

type findDevice struct {
	capture  func(context.Context, string) (adb.HierarchyCapture, error)
	dispatch func(context.Context, string, adb.DeviceCommand) error
}

func (d findDevice) CaptureHierarchy(ctx context.Context, s string) (adb.HierarchyCapture, error) {
	return d.capture(ctx, s)
}
func (d findDevice) Dispatch(ctx context.Context, s string, c adb.DeviceCommand) error {
	return d.dispatch(ctx, s, c)
}
func (d findDevice) DefaultDisplaySize(context.Context, string) (adb.DisplaySize, error) {
	return adb.DisplaySize{Width: 100, Height: 200}, nil
}

func (d findDevice) SelectorPoint(context.Context, string, string) (adb.TapCommand, error) {
	panic("absolute target must not query a selector")
}

func TestFindCommittedOutputAndSearchAttemptIsolation(t *testing.T) {
	for _, tc := range []struct {
		id, code                 string
		absent, oversized, pause bool
	}{
		{"id-less-card", "", false, false, false}, {"id-less-card", "", false, false, true}, {"id-less-card", constants.ElementNotFound, true, false, false},
		{"missing-container", constants.ElementContainerNotFound, false, false, false}, {"duplicate-titles", constants.ElementAmbiguous, false, false, false},
		{"target-missing-no-fallback", constants.ElementTargetNotFound, false, false, false}, {"id-less-card", constants.NodeOutputInvalid, false, true, false},
	} {
		t.Run(tc.id+tc.code, func(t *testing.T) {
			data, err := os.ReadFile("../../platform/adb/testdata/find-element-matcher.json")
			if err != nil {
				t.Fatal(err)
			}
			var vectors struct {
				Cases []struct {
					ID, XML   string
					Selection map[string]json.RawMessage
					Operands  map[string]json.RawMessage
				}
			}
			if err := json.Unmarshal(data, &vectors); err != nil {
				t.Fatal(err)
			}
			var config ir.Object
			var values map[string]json.RawMessage
			var xml string
			for _, v := range vectors.Cases {
				if v.ID == tc.id {
					config, values, xml = v.Selection, v.Operands, v.XML
					break
				}
			}
			if config == nil {
				t.Fatal("missing vector")
			}
			config["search"] = json.RawMessage(`{"direction":"DOWN","maxScrolls":2,"searchTimeoutMs":60000,"distancePercent":65,"durationMs":300,"settleMs":0}`)
			doc := document(t)
			doc.MinimumRuntimeVersion = "0.4.0"
			doc.RequiredCapabilities = []string{"android.device.control"}
			find := doc.Nodes[1]
			find.ID = "find"
			find.Type = constants.FindElementNodeType
			find.RuntimeHandler = find.Type
			find.Config = config
			find.Inputs = make(ir.Object)
			for k, v := range values {
				find.Inputs[k] = json.RawMessage(`{"source":"LITERAL","value":` + string(v) + `}`)
			}
			find.ErrorPolicy = constants.ErrorPolicyErrorBranch
			find.RetryPolicy.MaxAttempts = 3
			find.Messages = &ir.NodeMessages{Success: "Found item", Failure: "Item search failed"}
			consumer := doc.Nodes[2]
			consumer.Type = "android.tap"
			consumer.RuntimeHandler = consumer.Type
			consumer.Config = ir.Object{"targetMode": json.RawMessage(`"ABSOLUTE_PIXELS"`)}
			consumer.Inputs = ir.Object{"x": json.RawMessage(`{"source":"NODE_OUTPUT","nodeId":"find","field":"x"}`), "y": json.RawMessage(`{"source":"NODE_OUTPUT","nodeId":"find","field":"y"}`)}
			doc.Nodes = []ir.Node{doc.Nodes[0], find, consumer, doc.Nodes[3]}
			doc.Edges = []ir.Edge{{ID: "e1", SourceNodeID: "start", SourcePort: "success", TargetNodeID: "find"}, {ID: "e2", SourceNodeID: "find", SourcePort: "success", TargetNodeID: "consumer"}, {ID: "e3", SourceNodeID: "consumer", SourcePort: "success", TargetNodeID: "end"}, {ID: "error", SourceNodeID: "find", SourcePort: "error", TargetNodeID: "end"}}
			captures, swipes, taps := 0, 0, 0
			pauseRequested := false
			var f *integration
			device := findDevice{
				capture: func(ctx context.Context, _ string) (adb.HierarchyCapture, error) {
					captures++
					if tc.pause {
						pauseRequested = true
					}
					history := rows(t, f, 0)
					if len(history) != 2 || history[1].Status != constants.ExecutionRunning {
						t.Fatal("probe added attempts", history)
					}
					current := xml
					if tc.absent || (tc.code == "" && captures < 3) {
						current = strings.ReplaceAll(current, "Phiếu A", "different item")
					}
					if tc.oversized {
						current = strings.Replace(current, `class="Card"`, `class="Card" text="`+strings.Repeat("x", constants.MaxEventBytes)+`"`, 1)
					}
					snapshot, err := adb.ParseHierarchySnapshot(ctx, []byte(current))
					return adb.HierarchyCapture{Snapshot: snapshot, Display: image.Rect(0, 0, 100, 200)}, err
				},
				dispatch: func(_ context.Context, _ string, command adb.DeviceCommand) error {
					switch c := command.(type) {
					case adb.SwipeCommand:
						swipes++
					case adb.TapCommand:
						taps++
						history := rows(t, f, 0)
						if len(history) != 3 || history[1].Status != constants.ExecutionSucceeded || c.X != 50 || c.Y != 45 {
							t.Fatal("tap before correct committed output", history, c)
						}
					default:
						t.Fatal(command)
					}
					return nil
				},
			}
			f = integrationFixture(t, doc, []string{"1"}, nil, nil,
				registry.Registration{Type: find.Type, RuntimeHandler: find.Type, Run: findelement.NewFindElement(device).Invoke},
				registry.Registration{Type: consumer.Type, RuntimeHandler: consumer.Type, Run: tap.NewTap(device).Invoke})
			req := f.requests[0]
			req.State = &Continuation{}
			req.Permission = func(context.Context, int64, execution.Boundary) (bool, error) { return !pauseRequested, nil }
			defer req.State.Close()
			if err := req.State.Initialize(t.Context(), req, doc.EntryNodeID); err != nil {
				t.Fatal(err)
			}
			// A new visit must invalidate its previous output, including on failure.
			req.State.Values.CommittedOutputs = map[string]ir.Object{"find": {"x": json.RawMessage(`9`)}}
			result, err := f.runner.Run(t.Context(), req)
			if tc.pause {
				if err != nil || !result.Parked || captures != 3 || swipes != 2 || taps != 0 || len(rows(t, f, 0)) != 2 {
					t.Fatal("Pause interrupted or replayed Find", result, err, captures, swipes, taps)
				}
				pauseRequested = false
				result, err = f.runner.Run(t.Context(), req)
			}
			history := rows(t, f, 0)
			if err != nil || result.DeviceStatus != constants.ExecutionSucceeded {
				t.Fatal(result, err)
			}
			if tc.code == "" {
				if taps != 1 || captures != 3 || swipes != 2 || len(history) != 4 {
					t.Fatal(taps, captures, swipes, history)
				}
			} else {
				var command struct {
					Code      string
					Retryable bool
				}
				json.Unmarshal(history[1].Error, &command)
				if command.Code != tc.code || command.Retryable || taps != 0 || len(history) != 3 || history[1].Output != nil || req.State.Values.CommittedOutputs["find"] != nil {
					t.Fatal(command, taps, history)
				}
				if safe := execution.ProductSafeError(tc.code); safe.Code != constants.CommandFailed {
					t.Fatal("Product exposed Find error", safe)
				}
			}
			page, err := f.repo.ReplayEvents(t.Context(), 0, 100)
			if err != nil {
				t.Fatal(err)
			}
			attemptEvents, messages := 0, 0
			for _, e := range page.Events {
				if e.Type == constants.EventPublisherMessage {
					messages++
				}
				if e.NodeID == "find" {
					switch e.Type {
					case constants.EventAttemptStateChanged:
						attemptEvents++
					default:
						t.Fatal("probe event", e)
					}
				}
			}
			if attemptEvents != 2 || messages != 1 {
				t.Fatal("per-probe journal growth", attemptEvents, messages)
			}
		})
	}
}
