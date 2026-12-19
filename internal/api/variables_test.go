package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/A2MaTex/a2matex-runtime/internal/execution/ir"
	"github.com/A2MaTex/a2matex-runtime/internal/handlers/registry"
	"github.com/A2MaTex/a2matex-runtime/internal/validation/editorgraph"
	"github.com/A2MaTex/a2matex-runtime/internal/validation/nodecontract"
	validationservice "github.com/A2MaTex/a2matex-runtime/internal/validation/service"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
	xerror "github.com/A2MaTex/a2matex-runtime/pkg/x-error"
	"github.com/google/uuid"
)

func compileLoopExample(t *testing.T, f *startFixture, filename string, change ...func(*editorgraph.Graph)) (json.RawMessage, editorgraph.Graph) {
	t.Helper()
	raw, err := os.ReadFile("../../examples/t09/compile-" + filename + ".json")
	if err != nil {
		t.Fatal(err)
	}
	var example struct {
		EditorGraph editorgraph.Graph `json:"editorGraph"`
		InputSchema json.RawMessage   `json:"inputSchema"`
	}
	if err := json.Unmarshal(raw, &example); err != nil {
		t.Fatal(err)
	}
	for _, apply := range change {
		apply(&example.EditorGraph)
	}
	post := func(route string, body any) *httptest.ResponseRecorder {
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "/api/v1/"+route, bytes.NewReader(encoded))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+f.token)
		out := httptest.NewRecorder()
		f.router.ServeHTTP(out, req)
		return out
	}
	valid := post("workflow-validation", map[string]any{"editorGraph": example.EditorGraph})
	if valid.Code != http.StatusOK || !strings.Contains(valid.Body.String(), `"status":"VALID"`) {
		t.Fatal(valid.Code, valid.Body.String())
	}
	out := post("workflow-compilation", example)
	var result validationservice.CompilationResult
	if err := json.Unmarshal(out.Body.Bytes(), &result); err != nil || out.Code != http.StatusOK || result.Validation.Status != "VALID" {
		t.Fatal(out.Code, out.Body.String(), err)
	}
	var document ir.Document
	if err := json.Unmarshal(result.RuntimeIR, &document); err != nil {
		t.Fatal("loop version", document, err)
	}
	minimum := constants.RuntimeIRControlledLoopMinimumVersion
	for _, node := range document.Nodes {
		if node.Type == constants.SetVariableNodeType {
			minimum = constants.RuntimeIRVariableOperationsMinimumVersion
		}
	}
	if document.MinimumRuntimeVersion != minimum {
		t.Fatal("loop version", document)
	}
	return result.RuntimeIR, example.EditorGraph
}

func TestLoopExamplesFiniteReplayAndDeviceIsolation(t *testing.T) {
	for _, mode := range []string{"finite", "two isolated", "failed sibling"} {
		t.Run(mode, func(t *testing.T) {
			count := 1
			if mode != "finite" {
				count = 2
			}
			entered := make(chan registry.Invocation, count)
			release := []chan struct{}{make(chan struct{}), make(chan struct{})}
			var calls atomic.Int32
			f := multiDeviceStart(t, count, func(ctx context.Context, call registry.Invocation) (map[string]any, error) {
				calls.Add(1)
				select {
				case entered <- call:
				case <-ctx.Done():
					return nil, ctx.Err()
				}
				i := 0
				if call.ADBSerial == "device-1" {
					i = 1
				}
				select {
				case <-release[i]:
				case <-ctx.Done():
					return nil, ctx.Err()
				}
				if mode == "failed sibling" && i == 0 {
					return nil, xerror.CommandError{Code: constants.CommandFailed, Message: "controlled Tap failure"}
				}
				return map[string]any{}, nil
			})
			if mode == "finite" {
				compileLoopExample(t, f, "forever-tap")
				compileLoopExample(t, f, "forever-delay")
			}
			names := make(map[string]string)
			f.request.RuntimeIR, _ = compileLoopExample(t, f, "finite-tap", func(g *editorgraph.Graph) {
				for _, n := range g.Nodes {
					var name string
					json.Unmarshal(n.Editor["name"], &name)
					names[name] = n.ID
				}
				if count == 1 {
					return
				}
				id, rule := uuid.NewString(), uuid.NewString()
				names["verify_local_flag"] = id
				g.Nodes = append(g.Nodes, editorgraph.Node{
					ID: id, Type: constants.SwitchNodeType,
					Config:      editorgraph.JSONObject{"rules": json.RawMessage(`[{"id":"` + rule + `","operator":"IS_TRUE"}]`)},
					Bindings:    editorgraph.JSONObject{"value": json.RawMessage(`{"kind":"FLOW_VARIABLE","name":"continue_run"}`)},
					ErrorPolicy: constants.ErrorPolicyStop, Editor: editorgraph.JSONObject{},
				})
				for i := range g.Edges {
					if g.Edges[i].SourceNodeID == names["Tap"] {
						g.Edges[i].TargetNodeID = id
					}
				}
				g.Edges = append(g.Edges, editorgraph.Edge{ID: uuid.NewString(), SourceNodeID: id, SourcePort: rule, TargetNodeID: names["clear_flag"]}, editorgraph.Edge{ID: uuid.NewString(), SourceNodeID: id, SourcePort: "default", TargetNodeID: names["End"]})
			})
			for i := range f.request.Devices {
				f.request.Devices[i].Inputs = json.RawMessage(`{"continueRun":true}`)
			}
			created := f.post(t, t.Context(), f.request, http.StatusCreated)
			for range count {
				select {
				case call := <-entered:
					if string(call.Inputs["xPercent"]) != "50" {
						t.Fatal("cross-device input", call)
					}
				case <-time.After(3 * time.Second):
					t.Fatal("Tap not entered")
				}
			}
			close(release[0])
			if count == 2 {
				deadline := time.Now().Add(3 * time.Second)
				for {
					s, err := f.repo.SnapshotByID(t.Context(), created.RunGroup.ID)
					if err != nil {
						t.Fatal(err)
					}
					status := s.DeviceExecutions[0].Status
					if status == constants.ExecutionSucceeded || status == constants.ExecutionFailed {
						break
					}
					if time.Now().After(deadline) {
						t.Fatal("first member did not settle")
					}
					time.Sleep(time.Millisecond)
				}
				// Member 0 has cleared its flag; member 1 must still read its own true flag.
				close(release[1])
			}
			status := constants.ExecutionSucceeded
			if mode == "failed sibling" {
				status = constants.ExecutionFailed
			}
			final := f.settled(t, created.RunGroup.ID, status)
			for i, d := range final.DeviceExecutions {
				page, err := f.repo.Attempts(t.Context(), d.ID, 0, constants.MaxAttemptPageSize)
				if err != nil {
					t.Fatal(err)
				}
				trace := []string{"Start", "initialize_flag", "Switch", "Tap"}
				failed := mode == "failed sibling" && i == 0
				if !failed {
					if count == 2 {
						trace = append(trace, "verify_local_flag")
					}
					trace = append(trace, "clear_flag", "Switch", "End")
				}
				if len(page.Attempts) != len(trace) {
					t.Fatal("trace length", page)
				}
				for j, a := range page.Attempts {
					if a.NodeID != names[trace[j]] || a.Sequence != int64(j+1) || a.AttemptNumber != 1 {
						t.Fatal("loop trace", page)
					}
				}
				want := constants.ExecutionSucceeded
				if failed {
					want = constants.ExecutionFailed
				}
				if d.Status != want {
					t.Fatal("sibling outcome overwritten", d)
				}
			}
			before := f.counts(t)
			replayed := f.post(t, t.Context(), f.request, http.StatusOK)
			if replayed.RunGroup.ID != created.RunGroup.ID || f.counts(t) != before || calls.Load() != int32(count) {
				t.Fatal("replay dispatched")
			}
			if count == 1 {
				f.request.RequestID = uuid.NewString()
				f.request.Devices[0].Inputs = json.RawMessage(`{"continueRun":false}`)
				skipped := f.post(t, t.Context(), f.request, http.StatusCreated)
				f.settled(t, skipped.RunGroup.ID, constants.ExecutionSucceeded)
				page, err := f.repo.Attempts(t.Context(), skipped.DeviceExecutions[0].ID, 0, constants.MaxAttemptPageSize)
				if err != nil || len(page.Attempts) != 4 || calls.Load() != 1 {
					t.Fatal("false condition did not skip Tap", page, err)
				}
				f.request.RequestID = uuid.NewString()
				f.request.Devices[0].Inputs = json.RawMessage(`{"continueRun":true}`)
				fresh := f.post(t, t.Context(), f.request, http.StatusCreated)
				f.settled(t, fresh.RunGroup.ID, constants.ExecutionSucceeded)
				if fresh.RunGroup.ID == created.RunGroup.ID || calls.Load() != 2 {
					t.Fatal("fresh run did not start fresh")
				}
			}
			if mode == "failed sibling" {
				view := runAction(t, f, created.RunGroup.ID, "CANCEL", http.StatusConflict)
				if view.RunGroup.Summary.Failed != 1 || view.RunGroup.Summary.Succeeded != 1 || f.counts(t) != before {
					t.Fatal("late Cancel overwrote terminal members", view)
				}
			}
		})
	}
}

func TestVariableCompileStartPollAndReplay(t *testing.T) {
	f := startStore(t)
	close(f.resume)
	raw, err := os.ReadFile("../../examples/g18/compile-score.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, scenario := range []string{"low", "high", "replace", "failed overwrite", "fresh empty", "fresh normal"} {
		t.Run(scenario, func(t *testing.T) {
			var example struct {
				EditorGraph editorgraph.Graph `json:"editorGraph"`
				InputSchema json.RawMessage   `json:"inputSchema"`
			}
			if err := json.Unmarshal(raw, &example); err != nil {
				t.Fatal(err)
			}
			for i := range example.EditorGraph.Nodes {
				if example.EditorGraph.Nodes[i].Type == "flow.delay" {
					example.EditorGraph.Nodes[i].Bindings["durationMs"] = []byte(`{"kind":"LITERAL","value":0}`)
				}
			}
			branch, attempts, status := "low_wait", 6, constants.ExecutionSucceeded
			inputs := `{"score":30}`
			switch scenario {
			case "high":
				inputs, branch = `{"score":75}`, "high_wait"
			case "replace", "failed overwrite":
				extra := editorgraph.Node{ID: "try_replace", Type: constants.SetVariableNodeType,
					Config:   map[string]json.RawMessage{"scope": []byte(`"FLOW"`), "name": []byte(`"score"`)},
					Bindings: map[string]json.RawMessage{"value": []byte(`{"kind":"LITERAL","value":75}`)}, ErrorPolicy: constants.ErrorPolicyStop, Editor: editorgraph.JSONObject{}}
				if scenario == "failed overwrite" {
					extra.Bindings["value"] = []byte(`{"kind":"FLOW_VARIABLE","name":"missing"}`)
					extra.ErrorPolicy = constants.ErrorPolicyErrorBranch
					example.EditorGraph.Edges = append(example.EditorGraph.Edges, editorgraph.Edge{ID: "extra_error", SourceNodeID: extra.ID, SourcePort: constants.NodeErrorPort, TargetNodeID: "choose"})
				} else {
					branch = "high_wait"
				}
				example.EditorGraph.Nodes = append(example.EditorGraph.Nodes, extra)
				for i := range example.EditorGraph.Edges {
					if example.EditorGraph.Edges[i].SourceNodeID == "set_threshold" {
						example.EditorGraph.Edges[i].TargetNodeID = extra.ID
					}
				}
				example.EditorGraph.Edges = append(example.EditorGraph.Edges, editorgraph.Edge{ID: "extra_success", SourceNodeID: extra.ID, SourcePort: constants.NodeSuccessPort, TargetNodeID: "choose"})
				attempts++
			case "fresh empty":
				example.EditorGraph.Nodes = append(example.EditorGraph.Nodes[:1:1], example.EditorGraph.Nodes[3:]...)
				edges := []editorgraph.Edge{{ID: "start_choose", SourceNodeID: "start", SourcePort: constants.NodeSuccessPort, TargetNodeID: "choose"}}
				for _, edge := range example.EditorGraph.Edges {
					if edge.SourceNodeID == "choose" || edge.TargetNodeID == "end" {
						edges = append(edges, edge)
					}
				}
				example.EditorGraph.Edges = edges
				branch, attempts, status = "", 2, constants.ExecutionFailed
			}
			body, err := json.Marshal(example)
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest(http.MethodPost, "/api/v1/workflow-compilation", bytes.NewReader(body))
			req.Header.Set("Authorization", "Bearer "+f.token)
			req.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()
			f.router.ServeHTTP(response, req)
			var compiled validationservice.CompilationResult
			if err := json.Unmarshal(response.Body.Bytes(), &compiled); err != nil {
				t.Fatal(err)
			}
			if response.Code != http.StatusOK || compiled.Validation.Status != "VALID" || len(compiled.RuntimeIR) == 0 {
				t.Fatalf("compile: %d %s", response.Code, response.Body.String())
			}
			f.request.RuntimeIR, f.request.RequestID = compiled.RuntimeIR, uuid.NewString()
			f.request.Devices[0].Inputs = []byte(inputs)
			created := f.post(t, t.Context(), f.request, http.StatusCreated)
			terminal := f.settled(t, created.RunGroup.ID, status)
			page, err := f.repo.Attempts(t.Context(), terminal.DeviceExecutions[0].ID, 0, constants.MaxAttemptPageSize)
			if err != nil || len(page.Attempts) != attempts {
				t.Fatal(page, err)
			}
			seenBranch, seenFailure := false, false
			for _, attempt := range page.Attempts {
				if attempt.NodeID == branch {
					seenBranch = true
				}
				if attempt.Status == constants.ExecutionFailed {
					seenFailure = true
					if !strings.Contains(string(attempt.Error), constants.CommandInputUnsupported) || attempt.Output != nil {
						t.Fatal(attempt)
					}
				} else if attempt.Status != constants.ExecutionSucceeded {
					t.Fatal(attempt)
				}
				if strings.HasPrefix(attempt.NodeID, "set_") || attempt.NodeID == "choose" || attempt.NodeID == "try_replace" {
					if attempt.Status == constants.ExecutionSucceeded && string(attempt.Output) != "{}" {
						t.Fatal("assignment or route leaked into output")
					}
				}
			}
			if (branch != "" && !seenBranch) || seenFailure != (scenario == "failed overwrite" || scenario == "fresh empty") {
				t.Fatal(page)
			}
			poll := httptest.NewRequest(http.MethodGet, "/api/v1/runs/"+created.RunGroup.ID, nil)
			poll.Header.Set("Authorization", "Bearer "+f.token)
			polled := httptest.NewRecorder()
			f.router.ServeHTTP(polled, poll)
			if polled.Code != http.StatusOK || !strings.Contains(polled.Body.String(), `"status":"`+status+`"`) {
				t.Fatal(polled.Code, polled.Body.String())
			}
			before := f.counts(t)
			if replay := f.post(t, t.Context(), f.request, http.StatusOK); replay.RunGroup.ID != created.RunGroup.ID || f.counts(t) != before {
				t.Fatal("replay changed execution")
			}
		})
	}
}

func TestVariableRunIntentionalStopRetainsCommittedAssignments(t *testing.T) {
	f := startStore(t)
	raw, err := os.ReadFile("../../examples/g18/compile-score.json")
	if err != nil {
		t.Fatal(err)
	}
	var example map[string]json.RawMessage
	if err := json.Unmarshal(raw, &example); err != nil {
		t.Fatal(err)
	}
	catalog, err := nodecontract.NewDefaultRegistry()
	if err != nil {
		t.Fatal(err)
	}
	compiled, err := validationservice.New(catalog).Compile(example["editorGraph"], example["inputSchema"])
	if err != nil || compiled.Validation.Status != "VALID" {
		t.Fatal(compiled, err)
	}
	f.request.RuntimeIR, f.request.RequestID = compiled.RuntimeIR, uuid.NewString()
	f.request.Devices[0].Inputs = []byte(`{"score":30}`)
	created := f.post(t, t.Context(), f.request, http.StatusCreated)
	f.waitDelay(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	deadline, _ := ctx.Deadline()
	f.lifetime.PrepareStop(constants.ExecutionStopIntentional, deadline)
	if err := f.lifetime.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	terminal, err := f.repo.SnapshotByID(t.Context(), created.RunGroup.ID)
	if err != nil || terminal.RunGroup.Status != constants.ExecutionCancelled {
		t.Fatal(terminal, err)
	}
	page, err := f.repo.Attempts(t.Context(), terminal.DeviceExecutions[0].ID, 0, constants.MaxAttemptPageSize)
	if err != nil || len(page.Attempts) != 5 {
		t.Fatal(page, err)
	}
	for i, row := range page.Attempts {
		if i < 4 && row.Status != constants.ExecutionSucceeded {
			t.Fatal(row)
		}
		if i == 4 && (row.NodeID != "low_wait" || row.Status != constants.ExecutionCancelled) {
			t.Fatal(row)
		}
		if (row.NodeID == "set_score" || row.NodeID == "set_threshold") && string(row.Output) != "{}" {
			t.Fatal(row)
		}
	}
}
