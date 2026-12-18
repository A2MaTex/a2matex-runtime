package attempts

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/A2MaTex/a2matex-runtime/internal/execution"
	"github.com/A2MaTex/a2matex-runtime/internal/execution/bindings"
	"github.com/A2MaTex/a2matex-runtime/internal/execution/ir"
	"github.com/A2MaTex/a2matex-runtime/internal/execution/report"
	"github.com/A2MaTex/a2matex-runtime/internal/execution/retry"
	"github.com/A2MaTex/a2matex-runtime/internal/execution/routing"
	"github.com/A2MaTex/a2matex-runtime/internal/execution/variables"
	"github.com/A2MaTex/a2matex-runtime/internal/handlers/end"
	"github.com/A2MaTex/a2matex-runtime/internal/handlers/registry"
	"github.com/A2MaTex/a2matex-runtime/internal/handlers/savereport"
	"github.com/A2MaTex/a2matex-runtime/internal/handlers/switcher"
	"github.com/A2MaTex/a2matex-runtime/internal/platform/sqlitestore"
	"github.com/A2MaTex/a2matex-runtime/internal/repositories"
	"github.com/A2MaTex/a2matex-runtime/internal/services"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
	xerror "github.com/A2MaTex/a2matex-runtime/pkg/x-error"
	"github.com/google/uuid"
)

func storeFixture(t *testing.T, r Request) (*repositories.ExecutionRepository, *services.CheckpointService, *sqlitestore.Store) {
	t.Helper()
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
	repo := repositories.NewExecutionRepository(store)
	var schema json.RawMessage
	if r.Node.Type == constants.SaveReportNodeType {
		config, issues, err := report.DecodeConfig(t.Context(), r.Node.Config)
		if err != nil || len(issues) != 0 {
			t.Fatal(issues, err)
		}
		schema, err = json.Marshal(config.Columns())
		if err != nil {
			t.Fatal(err)
		}
	}
	_, err := repo.Admit(t.Context(), execution.Admission{RequestID: uuid.NewString(), RunGroupID: r.Ref.RunGroupID, Now: time.Now().Add(-time.Second), ReportSchema: schema,
		Devices: []execution.AdmissionDevice{{DeviceExecutionID: r.Ref.DeviceExecutionID, ADBSerial: r.ADBSerial, EntryNodeID: r.Node.ID}}})
	if err != nil {
		t.Fatal(err)
	}
	checkpoints := services.NewCheckpointService(repo, nil)
	t.Cleanup(func() {
		if err := checkpoints.Shutdown(context.Background()); err != nil {
			t.Error(err)
		}
	})
	return repo, checkpoints, store
}

func reportRequest() Request {
	r := requestFor(constants.SaveReportNodeType)
	r.Node.Config = ir.Object{"fields": json.RawMessage(`[{"name":"Result","type":"string","inputKey":"v"}]`)}
	r.Node.Inputs = ir.Object{"v": json.RawMessage(`{"source":"LITERAL","value":"PRIVATE saved"}`)}
	return r
}

func TestReportFinalOutcomePreservesConfirmedValues(t *testing.T) {
	for _, mode := range []string{"missing output", "missing variable", "wrong type", "oversize", "cancel", "timeout"} {
		for _, policy := range []string{constants.ErrorPolicyStop, constants.ErrorPolicyErrorBranch} {
			t.Run(mode+"/"+policy, func(t *testing.T) {
				r := reportRequest()
				repo, cp, store := storeFixture(t, r)
				got, err := coordinator(t, dependencies(t, r, savereport.Invoke, cp)).Run(t.Context(), r)
				if err != nil || !got.Finished || got.Outcome.Status != constants.ExecutionSucceeded {
					t.Fatal(got, err)
				}
				bridge := execution.AttemptRef{RunGroupID: r.Ref.RunGroupID, DeviceExecutionID: r.Ref.DeviceExecutionID, NodeID: "end", AttemptID: uuid.NewString()}
				if _, err := cp.BeginAttempt(t.Context(), execution.BeginAttemptRequest{AttemptRef: bridge, ExpectedDeviceStatus: constants.ExecutionRunning, ExpectedSequence: 1, AttemptNumber: 1, MaxAttempts: 1, Now: time.Now()}); err != nil {
					t.Fatal(err)
				}
				if _, err := cp.FinishAttempt(t.Context(), execution.FinishAttemptRequest{AttemptRef: bridge, NodeType: constants.SwitchNodeType, Status: constants.ExecutionSucceeded, Output: json.RawMessage(`{}`), NextNodeID: r.Node.ID, Now: time.Now()}); err != nil {
					t.Fatal(err)
				}
				r.Ref.AttemptID = uuid.NewString()
				r.ExpectedSequence = 2
				r.ExpectedDeviceStatus = constants.ExecutionRunning
				r.Node.ErrorPolicy = policy
				cancelled := false
				r.Control = func() Control { return Control{GroupCancellation: cancelled} }
				switch mode {
				case "missing output":
					r.Node.Inputs["v"] = json.RawMessage(`{"source":"NODE_OUTPUT","nodeId":"producer","field":"text"}`)
				case "missing variable":
					r.Node.Inputs["v"] = json.RawMessage(`{"source":"FLOW_VARIABLE","name":"missing"}`)
					r.Values.Variables = bindings.VariableView{RunGroupID: r.Ref.RunGroupID, DeviceExecutionID: r.Ref.DeviceExecutionID, Lookup: func(context.Context, constants.VariableScope, string) (json.RawMessage, bool, error) {
						return nil, false, nil
					}}
				case "wrong type":
					r.Node.Inputs["v"] = json.RawMessage(`{"source":"LITERAL","value":false}`)
				case "oversize":
					raw, _ := json.Marshal(map[string]any{"source": "LITERAL", "value": strings.Repeat("x", constants.ReportMaxBytes)})
					r.Node.Inputs["v"] = raw
				case "timeout":
					r.Node.TimeoutMS = 1
				}
				calls := 0
				handler := func(ctx context.Context, call registry.Invocation) (map[string]any, error) {
					calls++
					out, err := savereport.Invoke(ctx, call)
					if mode == "cancel" {
						cancelled = true
					}
					if mode == "timeout" {
						<-ctx.Done()
					}
					return out, err
				}
				got, err = coordinator(t, dependencies(t, r, handler, cp)).Run(t.Context(), r)
				if err != nil || !got.Finished || got.Outcome.Status == constants.ExecutionSucceeded || got.Retry != nil {
					t.Fatal(got, err)
				}
				if mode != "cancel" && ((policy == constants.ErrorPolicyErrorBranch && got.NextNodeID != "end") || (policy == constants.ErrorPolicyStop && got.NextNodeID != "")) {
					t.Fatal("error route", got)
				}
				var raw []byte
				var sequence int64
				if err := store.DB().QueryRowContext(t.Context(), "SELECT report_values_json,report_sequence FROM device_executions WHERE id=?", r.Ref.DeviceExecutionID).Scan(&raw, &sequence); err != nil {
					t.Fatal(err)
				}
				if string(raw) != `{"Result":"PRIVATE saved"}` || sequence != 1 {
					t.Fatal("failed save replaced confirmed report")
				}
				if got.Outcome.Output != nil || len(storedAttempts(t, repo, r)) != 3 || calls > 1 {
					t.Fatal("failed visit retained output or redispatched")
				}
			})
		}
	}
}

func TestReportUncertainFinishDoesNotRedispatch(t *testing.T) {
	for _, commit := range []bool{false, true} {
		t.Run(map[bool]string{false: "rollback", true: "committed"}[commit], func(t *testing.T) {
			r := reportRequest()
			repo, _, store := storeFixture(t, r)
			uncertain := &uncertainRepository{ExecutionRepository: repo, at: 2, commit: commit}
			cp := services.NewCheckpointService(uncertain, nil)
			t.Cleanup(func() { _ = cp.Shutdown(context.Background()) })
			calls := 0
			handler := func(ctx context.Context, call registry.Invocation) (map[string]any, error) {
				calls++
				return savereport.Invoke(ctx, call)
			}
			got, err := coordinator(t, dependencies(t, r, handler, cp)).Run(t.Context(), r)
			if calls != 1 || uncertain.writes != 2 || uncertain.readbacks != 1 {
				t.Fatal("report dispatch/read-back count", calls, uncertain)
			}
			if commit {
				if err != nil || !got.Finished || got.NextNodeID != "end" {
					t.Fatal(got, err)
				}
			} else if err == nil || got.Finished || got.NextNodeID != "" {
				t.Fatal("unconfirmed continuation", got, err)
			}
			var saved int
			if err := store.DB().QueryRowContext(t.Context(), "SELECT count(*) FROM device_executions WHERE report_values_json IS NOT NULL").Scan(&saved); err != nil || saved != map[bool]int{false: 0, true: 1}[commit] {
				t.Fatal(saved, err)
			}
		})
	}
}

func httpRequest() Request {
	r := requestFor(constants.CallAPINodeType)
	_ = json.Unmarshal([]byte(`{"method":"GET","origin":"https://api.example.com","query":[],"headers":[],"authorization":{"type":"NONE"},"body":{"type":"NONE"},"responseMode":"REQUIRE_2XX"}`), &r.Node.Config)
	r.Node.Inputs = ir.Object{"requestPath": json.RawMessage(`{"source":"LITERAL","value":"/private"}`)}
	return r
}

func httpOutput() map[string]any {
	return map[string]any{"statusCode": 200, "httpOk": true, "responseText": "private-response-👋", "responseTruncated": false, "uploadedBytes": 0}
}

func observeHTTP(t *testing.T, call registry.Invocation, output map[string]any) {
	t.Helper()
	if _, err := call.SendHTTP(t.Context(), &http.Request{}); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(output)
	summary, ok := execution.HTTPOutputSummary(raw)
	if !ok || call.ObserveHTTP(summary) != nil {
		t.Fatal("invalid controlled observation")
	}
}

func TestHTTPCheckpointPrivacyAndFailureEvidence(t *testing.T) {
	for _, scenario := range []string{"success", "body failure", "cancel", "timeout", "binding", "mismatch", "output invalid", "missing"} {
		t.Run(scenario, func(t *testing.T) {
			r := httpRequest()
			r.Node.ErrorPolicy = constants.ErrorPolicyErrorBranch
			if scenario == "timeout" {
				r.Node.TimeoutMS = 1
			}
			if scenario == "binding" {
				r.Node.Inputs["requestPath"] = json.RawMessage(`{"source":"WORKFLOW_INPUT","inputName":"missing"}`)
			}
			repo, checkpoint, store := storeFixture(t, r)
			cancelled := false
			r.Control = func() Control { return Control{GroupCancellation: cancelled} }
			calls := 0
			handler := func(attempt context.Context, call registry.Invocation) (map[string]any, error) {
				calls++
				output := httpOutput()
				if scenario == "body failure" {
					status, ok := 200, true
					if err := call.ObserveHTTP(execution.HTTPAttemptSummary{RemoteOutcome: constants.CallAPIRemoteResponseReceived, StatusCode: &status, HTTPOk: &ok}); err != nil {
						t.Fatal(err)
					}
				} else if scenario != "missing" {
					observeHTTP(t, call, output)
				}
				switch scenario {
				case "body failure":
					return output, xerror.CommandError{Code: constants.HTTPTransportFailed, Message: "private-request-token", Retryable: true}
				case "cancel":
					cancelled = true
				case "timeout":
					<-attempt.Done()
				case "mismatch":
					output["statusCode"], output["httpOk"] = 404, false
				case "output invalid":
					output["responseText"] = strings.Repeat("x", constants.CallAPIMaxResponseTextBytes+1)
				}
				return output, nil
			}
			got, err := coordinator(t, dependencies(t, r, handler, checkpoint)).Run(t.Context(), r)
			if err != nil || !got.Finished {
				t.Fatal(got, err)
			}
			var storedOutput, storedError []byte
			if err := store.DB().QueryRowContext(t.Context(), "SELECT output_json, error_json FROM node_attempts WHERE id = ?", r.Ref.AttemptID).Scan(&storedOutput, &storedError); err != nil {
				t.Fatal(err)
			}
			page, err := repo.ReplayEvents(t.Context(), 0, 100)
			if err != nil {
				t.Fatal(err)
			}
			wire, _ := json.Marshal(page)
			if strings.Contains(string(wire)+string(storedOutput)+string(storedError), "private-") || strings.Contains(string(storedOutput), "responseText") {
				t.Fatal("sensitive data entered history")
			}
			if scenario == "success" {
				if !strings.Contains(string(got.Outcome.Output), "private-response") || len(storedOutput) == 0 || got.NextNodeID != "end" {
					t.Fatal("full RAM output lost", got, string(storedOutput))
				}
				summary, ok := execution.DecodeHTTPSummary(storedOutput)
				if !ok || !summary.Successful() {
					t.Fatal("unsafe stored projection", string(storedOutput))
				}
			} else if storedOutput != nil || got.Outcome.Output != nil {
				t.Fatal("failed visit retained successful output")
			}
			if scenario == "binding" && calls != 0 {
				t.Fatal("binding error dispatched HTTP")
			}
			if scenario == "body failure" && (got.Outcome.Error.Code != constants.HTTPTransportFailed || got.NextNodeID != "end" || got.Retry != nil) {
				t.Fatal("HTTP error routing/retry", got)
			}
			terminal := 0
			for _, event := range page.Events {
				if event.Type != constants.EventAttemptStateChanged {
					continue
				}
				var payload map[string]json.RawMessage
				_ = json.Unmarshal(event.Payload, &payload)
				if string(payload["status"]) == `"RUNNING"` {
					continue
				}
				terminal++
				if scenario != "success" {
					summary, ok := execution.DecodeHTTPSummary(payload["httpSummary"])
					want := constants.CallAPIRemoteResponseReceived
					if scenario == "binding" {
						want = constants.CallAPIRemoteNotSent
					}
					if scenario == "missing" {
						want = constants.CallAPIRemoteUnknown
					}
					if !ok || summary.RemoteOutcome != want {
						t.Fatal("lost terminal evidence", string(event.Payload))
					}
				}
			}
			if terminal != 1 {
				t.Fatal("extra/missing terminal event", terminal)
			}
		})
	}
}

func TestHTTPUncertainCheckpointAndDirectGuards(t *testing.T) {
	for _, commit := range []bool{false, true} {
		t.Run(map[bool]string{true: "committed", false: "rolled back"}[commit], func(t *testing.T) {
			r := httpRequest()
			repo, _, _ := storeFixture(t, r)
			uncertain := &uncertainRepository{ExecutionRepository: repo, at: 2, commit: commit}
			checkpoint := services.NewCheckpointService(uncertain, nil)
			t.Cleanup(func() { _ = checkpoint.Shutdown(context.Background()) })
			got, err := coordinator(t, dependencies(t, r, func(_ context.Context, call registry.Invocation) (map[string]any, error) {
				output := httpOutput()
				observeHTTP(t, call, output)
				return output, nil
			}, checkpoint)).Run(t.Context(), r)
			if commit {
				if err != nil || !got.Finished || !strings.Contains(string(got.Outcome.Output), "private-response") || uncertain.readbacks != 1 {
					t.Fatal(got, err)
				}
			} else {
				if err == nil {
					t.Fatal("unconfirmed finish accepted")
				}
				assertUnreleased(t, got, true)
			}
			stored := storedAttempts(t, repo, r)[0]
			if strings.Contains(string(stored.Output), "responseText") || (!commit && stored.Output != nil) {
				t.Fatal("unsafe read-back", stored)
			}
		})
	}
	r := httpRequest()
	repo, checkpoint, _ := storeFixture(t, r)
	begin := execution.BeginAttemptRequest{AttemptRef: r.Ref, ExpectedDeviceStatus: constants.ExecutionQueued, AttemptNumber: 1, MaxAttempts: 1, Now: time.Now()}
	if _, err := checkpoint.BeginAttempt(t.Context(), begin); err != nil {
		t.Fatal(err)
	}
	full, _ := json.Marshal(httpOutput())
	summary, _ := execution.HTTPOutputSummary(full)
	safe, _ := json.Marshal(summary)
	for _, bad := range []execution.FinishAttemptRequest{
		{NodeType: constants.CallAPINodeType, Status: constants.ExecutionSucceeded, Output: full},
		{NodeType: constants.CallAPINodeType, Status: constants.ExecutionSucceeded, Output: json.RawMessage(`{"remoteOutcome":"UNKNOWN"}`)},
		{NodeType: constants.CallAPINodeType, Status: constants.ExecutionFailed, Output: safe, HTTPSummary: &summary},
		{NodeType: "flow.start", Status: constants.ExecutionSucceeded, Output: json.RawMessage(`{}`), HTTPSummary: &summary},
	} {
		bad.AttemptRef, bad.Now = r.Ref, time.Now()
		if _, err := checkpoint.FinishAttempt(t.Context(), bad); !errors.Is(err, xerror.ErrExecutionInvalidInput) {
			t.Fatal("unsafe direct finish accepted", err)
		}
	}
	if got := storedAttempts(t, repo, r); got[0].Status != constants.ExecutionRunning {
		t.Fatal("guard wrote a checkpoint", got)
	}
	finish := execution.FinishAttemptRequest{AttemptRef: r.Ref, NodeType: constants.CallAPINodeType, Status: constants.ExecutionSucceeded, Output: safe, HTTPSummary: &summary, Now: time.Now()}
	if _, err := checkpoint.FinishAttempt(t.Context(), finish); err != nil {
		t.Fatal(err)
	}
	if result, err := checkpoint.FinishAttempt(t.Context(), finish); err != nil || result.Disposition != constants.CheckpointAlreadyFinalized {
		t.Fatal(result, err)
	}
}
func storedAttempts(t *testing.T, repo *repositories.ExecutionRepository, r Request) []execution.NodeAttempt {
	t.Helper()
	page, err := repo.Attempts(t.Context(), r.Ref.DeviceExecutionID, 0, constants.MaxAttemptPageSize)
	if err != nil {
		t.Fatal(err)
	}
	return page.Attempts
}
func assertStoredResult(t *testing.T, repo *repositories.ExecutionRepository, r Request, result Result) {
	t.Helper()
	rows := storedAttempts(t, repo, r)
	if len(rows) == 0 {
		t.Fatal("no attempt history")
	}
	row := rows[len(rows)-1]
	if row.ID != r.Ref.AttemptID || row.Status != result.Outcome.Status || row.Sequence != result.Sequence || string(row.Output) != string(result.Outcome.Output) {
		t.Fatalf("stored outcome: %+v, result %+v", row, result)
	}
	events, err := repo.ReplayEvents(t.Context(), 0, constants.MaxEventPageSize)
	if err != nil {
		t.Fatal(err)
	}
	terminal := 0
	for _, event := range events.Events {
		if event.Type != constants.EventAttemptStateChanged || event.NodeAttemptID != r.Ref.AttemptID {
			continue
		}
		var payload struct {
			Status        string
			AttemptNumber int
			Output        json.RawMessage
			Error         json.RawMessage
		}
		if err := json.Unmarshal(event.Payload, &payload); err != nil {
			t.Fatal(err)
		}
		if payload.Status == constants.ExecutionRunning {
			continue
		}
		terminal++
		if payload.Status != row.Status || payload.AttemptNumber != r.AttemptNumber || string(payload.Output) != string(row.Output) || string(payload.Error) != string(row.Error) {
			t.Fatalf("event disagrees with row: %s %+v", event.Payload, row)
		}
	}
	if terminal != 1 {
		t.Fatalf("terminal events=%d", terminal)
	}
	snapshot, err := repo.SnapshotByID(t.Context(), r.Ref.RunGroupID)
	if err != nil {
		t.Fatal(err)
	}
	device := snapshot.DeviceExecutions[0]
	if result.NextNodeID != "" {
		if device.Status != constants.ExecutionRunning || device.NextNodeID == nil || *device.NextNodeID != result.NextNodeID {
			t.Fatalf("position: %+v", device)
		}
	} else {
		want := result.Outcome.Status
		if want == constants.ExecutionTimedOut {
			want = constants.ExecutionFailed
		}
		if device.Status != want || device.NextNodeID != nil || snapshot.RunGroup.Status != want {
			t.Fatalf("terminal snapshot: %+v", snapshot)
		}
	}
}

func switchRequest() Request {
	r := requestFor(constants.SwitchNodeType)
	r.Node.Config = ir.Object{"rules": []byte(`[{"id":"bfbb31bc-d4b5-44ec-b9eb-a09d68e74083","operator":"LT"},{"id":"db505e3c-49b6-47e5-bd5d-f2a935bef173","operator":"LT"}]`)}
	r.Node.Inputs = ir.Object{
		"value":                                []byte(`{"source":"WORKFLOW_INPUT","inputName":"score"}`),
		"bfbb31bc-d4b5-44ec-b9eb-a09d68e74083": []byte(`{"source":"LITERAL","value":50}`),
		"db505e3c-49b6-47e5-bd5d-f2a935bef173": []byte(`{"source":"LITERAL","value":100}`),
	}
	r.Values.WorkflowInputs = ir.Object{"score": []byte("30")}
	r.Node.RetryPolicy.MaxAttempts = 3
	return r
}

func TestSQLiteVariableSwitchReads(t *testing.T) {
	const first = "bfbb31bc-d4b5-44ec-b9eb-a09d68e74083"
	const second = "db505e3c-49b6-47e5-bd5d-f2a935bef173"
	for _, tc := range []struct {
		name, score, status, code                               string
		unvisited, closed, noView, timeout, cancel, stop, unary bool
	}{
		{name: "lazy first match", score: "30", status: constants.ExecutionSucceeded},
		{name: "reached missing error branch", score: "75", status: constants.ExecutionFailed, code: constants.CommandInputUnsupported},
		{name: "reached missing STOP", score: "75", status: constants.ExecutionFailed, code: constants.CommandInputUnsupported, stop: true},
		{name: "nil context in skipped operand", score: "30", status: constants.ExecutionSucceeded, unvisited: true, noView: true},
		{name: "closed store in skipped operand", score: "30", status: constants.ExecutionSucceeded, unvisited: true, closed: true},
		{name: "closed store reached", score: "30", status: constants.ExecutionFailed, code: constants.InternalError, closed: true},
		{name: "missing context reached", score: "30", status: constants.ExecutionFailed, code: constants.InternalError, noView: true},
		{name: "attempt deadline error branch", score: "30", status: constants.ExecutionTimedOut, code: constants.NodeTimedOut, timeout: true},
		{name: "owner cancellation", score: "30", status: constants.ExecutionCancelled, cancel: true},
		{name: "unary false is present", score: "false", status: constants.ExecutionSucceeded, unary: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := switchRequest()
			r.Node.ErrorPolicy = constants.ErrorPolicyErrorBranch
			if tc.stop {
				r.Node.ErrorPolicy = constants.ErrorPolicyStop
			}
			r.Node.Inputs["value"] = []byte(`{"source":"FLOW_VARIABLE","name":"score"}`)
			r.Node.Inputs[first] = []byte(`{"source":"GLOBAL_VARIABLE","name":"threshold"}`)
			r.Node.Inputs[second] = []byte(`{"source":"FLOW_VARIABLE","name":"missing"}`)
			if tc.unvisited {
				r.Node.Inputs["value"] = []byte(`{"source":"LITERAL","value":30}`)
				r.Node.Inputs[first] = []byte(`{"source":"LITERAL","value":50}`)
			}
			if tc.unary {
				r.Node.Config["rules"] = []byte(`[{"id":"` + first + `","operator":"IS_FALSE"}]`)
				delete(r.Node.Inputs, first)
				delete(r.Node.Inputs, second)
			}
			if tc.timeout {
				r.Node.TimeoutMS = 1
			}
			ram, err := variables.New(r.Ref.RunGroupID, []string{r.Ref.DeviceExecutionID})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := ram.Close(context.Background()); err != nil {
					t.Error(err)
				}
			})
			for name, value := range map[string]string{"score": tc.score, "threshold": "50"} {
				scope := constants.VariableScopeFlow
				if name == "threshold" {
					scope = constants.VariableScopeRunGroup
				}
				_, err := ram.Apply(t.Context(), execution.VariableWrite{AttemptRef: execution.AttemptRef{RunGroupID: r.Ref.RunGroupID, DeviceExecutionID: r.Ref.DeviceExecutionID, NodeID: "seed", AttemptID: uuid.NewString()}, Scope: scope, Name: name, Value: []byte(value)}, func(context.Context) (execution.CheckpointResult, error) {
					return execution.CheckpointResult{Disposition: constants.CheckpointCommitted, Sequence: 1, Cursor: "1"}, nil
				})
				if err != nil {
					t.Fatal(err)
				}
			}
			if tc.closed {
				if err := ram.Close(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			runCtx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var cancelled atomic.Bool
			r.Control = func() Control { return Control{GroupCancellation: cancelled.Load()} }
			reads := map[string]int{}
			if !tc.noView {
				r.Values.Variables = bindings.VariableView{RunGroupID: r.Ref.RunGroupID, DeviceExecutionID: r.Ref.DeviceExecutionID, Lookup: func(ctx context.Context, scope constants.VariableScope, name string) (json.RawMessage, bool, error) {
					reads[name]++
					if _, ok := ctx.Deadline(); !ok {
						t.Fatal("Switch lookup lost attempt deadline")
					}
					if tc.timeout {
						<-ctx.Done()
						return nil, false, ctx.Err()
					}
					if tc.cancel {
						cancelled.Store(true)
						cancel()
						return nil, false, ctx.Err()
					}
					return ram.Get(ctx, r.Ref.DeviceExecutionID, scope, name)
				}}
			}
			repo, checkpoints, _ := storeFixture(t, r)
			got, err := coordinator(t, dependencies(t, r, switcher.Invoke, checkpoints)).Run(runCtx, r)
			if err != nil || !got.Finished || got.Outcome.Status != tc.status || got.Retry != nil {
				t.Fatalf("%+v %v", got, err)
			}
			if tc.code != "" && (got.Outcome.Error == nil || got.Outcome.Error.Code != tc.code) {
				t.Fatalf("wrong classification: %+v", got)
			}
			fatal := tc.closed && !tc.unvisited || tc.noView && !tc.unvisited || tc.cancel || tc.stop
			if fatal && got.NextNodeID != "" {
				t.Fatal("stop/failure dispatched successor", got.NextNodeID)
			}
			if !fatal && got.NextNodeID != "end" {
				t.Fatal("routable result lost successor", got.NextNodeID)
			}
			if tc.unvisited && len(reads) != 0 {
				t.Fatal("skipped operand invoked reader", reads)
			}
			if tc.name == "lazy first match" && (reads["score"] != 1 || reads["threshold"] != 1 || reads["missing"] != 0) {
				t.Fatal("not lazy", reads)
			}
			if tc.unary && (reads["score"] != 1 || len(reads) != 1) {
				t.Fatal("unary rule read RHS", reads)
			}
			assertStoredResult(t, repo, r, got)
		})
	}
}

func TestSQLiteSwitchOutcomes(t *testing.T) {
	for _, tc := range []struct {
		name, score                    string
		missing, errorBranch, producer bool
		status                         string
	}{
		{"first match", "30", false, false, false, constants.ExecutionSucceeded},
		{"second match", "75", false, false, false, constants.ExecutionSucceeded},
		{"default", "150", false, false, false, constants.ExecutionSucceeded},
		{"unvisited missing output", "30", true, false, false, constants.ExecutionSucceeded},
		{"reached missing output STOP", "75", true, false, false, constants.ExecutionFailed},
		{"reached missing output ERROR_BRANCH", "75", true, true, false, constants.ExecutionFailed},
		{"type mismatch", `"75"`, false, true, false, constants.ExecutionFailed},
		{"committed producer", "7", false, false, true, constants.ExecutionSucceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := switchRequest()
			r.Values.WorkflowInputs["score"] = []byte(tc.score)
			if tc.missing {
				r.Node.Inputs["db505e3c-49b6-47e5-bd5d-f2a935bef173"] = []byte(`{"source":"NODE_OUTPUT","nodeId":"producer","field":"durationMs"}`)
			}
			if tc.errorBranch {
				r.Node.ErrorPolicy = constants.ErrorPolicyErrorBranch
			}
			if tc.producer {
				r.Node.Inputs["value"] = []byte(`{"source":"NODE_OUTPUT","nodeId":"producer","field":"durationMs"}`)
				r.Values.CommittedOutputs = map[string]ir.Object{"producer": {"durationMs": []byte("7")}}
			}
			repo, checkpoints, _ := storeFixture(t, r)
			handler := func(ctx context.Context, call registry.Invocation) (map[string]any, error) {
				if rows := storedAttempts(t, repo, r); len(rows) != 1 || rows[0].Status != constants.ExecutionRunning {
					t.Fatal("evaluation preceded confirmed begin")
				}
				return switcher.Invoke(ctx, call)
			}
			got, err := coordinator(t, dependencies(t, r, handler, checkpoints)).Run(t.Context(), r)
			if err != nil || !got.Finished || got.Outcome.Status != tc.status || got.Retry != nil {
				t.Fatalf("%+v %v", got, err)
			}
			if tc.status == constants.ExecutionSucceeded && string(got.Outcome.Output) != "{}" {
				t.Fatal("Switch output is not empty")
			}
			if tc.status == constants.ExecutionFailed && (got.Outcome.Error == nil || got.Outcome.Error.Code != constants.CommandInputUnsupported || got.Outcome.Error.Retryable) {
				t.Fatalf("unsafe failure: %+v", got)
			}
			assertStoredResult(t, repo, r, got)
		})
	}
}

func TestSwitchCheckpointFaultsDoNotReleaseContinuation(t *testing.T) {
	for _, beginFailure := range []bool{true, false} {
		r := switchRequest()
		s := &checkpointStub{}
		failure := func(context.Context, execution.FinishAttemptRequest) (execution.CheckpointResult, error) {
			return execution.CheckpointResult{}, xerror.ErrExecutionCommitUnknown
		}
		if beginFailure {
			s.begin = func(context.Context, execution.BeginAttemptRequest) (execution.CheckpointResult, error) {
				return execution.CheckpointResult{}, xerror.ErrExecutionCommitUnknown
			}
		} else {
			s.finish = failure
		}
		calls := 0
		handler := func(ctx context.Context, call registry.Invocation) (map[string]any, error) {
			calls++
			return switcher.Invoke(ctx, call)
		}
		got, err := coordinator(t, dependencies(t, r, handler, s)).Run(t.Context(), r)
		if !errors.Is(err, xerror.ErrExecutionCommitUnknown) || (calls == 0) != beginFailure {
			t.Fatalf("%+v %v calls=%d", got, err, calls)
		}
		assertUnreleased(t, got, !beginFailure)
	}
}

func TestSQLiteOrdinaryOutcomes(t *testing.T) {
	for _, tc := range []struct {
		name, kind, status, code string
		errorBranch              bool
		handler                  registry.Handler
	}{
		{"success", "flow.start", constants.ExecutionSucceeded, "", false, emptyHandler},
		{"end", "flow.end", constants.ExecutionSucceeded, "", false, end.Invoke},
		{"handler failure", "flow.start", constants.ExecutionFailed, constants.CommandFailed, true, func(context.Context, registry.Invocation) (map[string]any, error) {
			return nil, xerror.CommandError{Code: constants.CommandFailed, Message: "Command could not complete"}
		}},
		{"invalid output", "flow.start", constants.ExecutionFailed, constants.NodeOutputInvalid, false, func(context.Context, registry.Invocation) (map[string]any, error) {
			return map[string]any{"private": "not allowed"}, nil
		}},
		{"timeout", "flow.start", constants.ExecutionTimedOut, constants.NodeTimedOut, true, func(ctx context.Context, _ registry.Invocation) (map[string]any, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := requestFor(tc.kind)
			if tc.errorBranch {
				r.Node.ErrorPolicy = constants.ErrorPolicyErrorBranch
			}
			if tc.name == "timeout" {
				r.Node.TimeoutMS = 1
			}
			repo, checkpoints, _ := storeFixture(t, r)
			calls := 0
			c := coordinator(t, dependencies(t, r, func(ctx context.Context, call registry.Invocation) (map[string]any, error) {
				calls++
				rows := storedAttempts(t, repo, r)
				if len(rows) != 1 || rows[0].Status != constants.ExecutionRunning || rows[0].FinishedAt != nil {
					t.Fatalf("handler ran before durable begin: %+v", rows)
				}
				if call.ADBSerial != r.ADBSerial || call.StageScreenshot != nil {
					t.Fatalf("invocation: %+v", call)
				}
				return tc.handler(ctx, call)
			}, checkpoints))
			got, err := c.Run(t.Context(), r)
			if err != nil || !got.Began || !got.Finished || got.Outcome.Status != tc.status || calls != 1 || got.Retry != nil {
				t.Fatalf("attempt: %+v %v calls=%d", got, err, calls)
			}
			if tc.code != "" && (got.Outcome.Error == nil || got.Outcome.Error.Code != tc.code) {
				t.Fatalf("error: %+v", got.Outcome)
			}
			assertStoredResult(t, repo, r, got)
		})
	}
}

func TestSQLiteBindingFailureAndSafeRetries(t *testing.T) {
	t.Run("binding failure is checkpointed without invocation", func(t *testing.T) {
		r := requestFor("flow.delay")
		r.Node.Inputs = ir.Object{"durationMs": json.RawMessage(`{"source":"WORKFLOW_INPUT","inputName":"duration"}`)}
		r.Node.ErrorPolicy = constants.ErrorPolicyErrorBranch
		repo, checkpoints, _ := storeFixture(t, r)
		calls := 0
		c := coordinator(t, dependencies(t, r, func(context.Context, registry.Invocation) (map[string]any, error) { calls++; return nil, nil }, checkpoints))
		got, err := c.Run(t.Context(), r)
		if err != nil || calls != 0 || got.Outcome.Error == nil || got.Outcome.Error.Code != constants.CommandInputUnsupported || got.NextNodeID != "end" {
			t.Fatalf("binding failure: %+v %v calls=%d", got, err, calls)
		}
		assertStoredResult(t, repo, r, got)
	})
	t.Run("safe retry returns without waiting; next call requires fresh identity", func(t *testing.T) {
		r := requestFor("flow.start")
		r.Node.RetryPolicy = ir.RetryPolicy{MaxAttempts: 2}
		r.Node.ErrorPolicy = constants.ErrorPolicyErrorBranch
		repo, checkpoints, _ := storeFixture(t, r)
		calls := 0
		c := coordinator(t, dependencies(t, r, func(context.Context, registry.Invocation) (map[string]any, error) {
			calls++
			return nil, xerror.CommandError{Code: constants.CommandStartFailed, Message: "Command could not start", Retryable: true}
		}, checkpoints))
		first, err := c.Run(t.Context(), r)
		if err != nil || first.Retry == nil || first.NextNodeID != r.Node.ID || calls != 1 {
			t.Fatalf("retry proposal: %+v %v", first, err)
		}
		assertStoredResult(t, repo, r, first)
		if err := retry.Wait(t.Context(), first.Retry.DelayMS); err != nil {
			t.Fatal(err)
		}
		r.PreviousAttemptID = r.Ref.AttemptID
		r.Ref.AttemptID = uuid.NewString()
		r.AttemptNumber = 2
		r.ExpectedSequence = first.Sequence
		r.ExpectedDeviceStatus = constants.ExecutionRunning
		second, err := c.Run(t.Context(), r)
		if err != nil || second.Sequence != 2 || second.Retry != nil || second.NextNodeID != "end" || calls != 2 {
			t.Fatalf("exhaustion: %+v %v", second, err)
		}
		assertStoredResult(t, repo, r, second)
		rows := storedAttempts(t, repo, r)
		if len(rows) != 2 || rows[0].Status != constants.ExecutionFailed || rows[1].Status != constants.ExecutionFailed {
			t.Fatalf("history: %+v", rows)
		}
		events, err := repo.ReplayEvents(t.Context(), 0, constants.MaxEventPageSize)
		if err != nil {
			t.Fatal(err)
		}
		scheduled := 0
		for _, event := range events.Events {
			if event.Type == constants.EventRetryScheduled {
				scheduled++
			}
		}
		if scheduled != 1 {
			t.Fatalf("retry events=%d", scheduled)
		}
	})
}

func TestSQLiteCommittedOutputHandoff(t *testing.T) {
	r := requestFor("flow.delay")
	r.Node.Inputs = ir.Object{"durationMs": json.RawMessage(`{"source":"LITERAL","value":7}`)}
	r.Values = bindings.Values{CommittedOutputs: map[string]ir.Object{}}
	repo, checkpoints, _ := storeFixture(t, r)
	var returned map[string]any
	d := dependencies(t, r, func(_ context.Context, call registry.Invocation) (map[string]any, error) {
		var value int
		if err := json.Unmarshal(call.Inputs["durationMs"], &value); err != nil {
			t.Fatal(err)
		}
		returned = map[string]any{"durationMs": value}
		return returned, nil
	}, checkpoints)
	consumer := r.Node
	consumer.ID = "consumer"
	consumer.Inputs = ir.Object{"durationMs": json.RawMessage(`{"source":"NODE_OUTPUT","nodeId":"node","field":"durationMs"}`)}
	routes, err := routing.New(t.Context(), ir.Document{Nodes: []ir.Node{r.Node, consumer, {ID: "end", Type: constants.EndNodeType, ErrorPolicy: constants.ErrorPolicyStop}},
		Edges: []ir.Edge{{SourceNodeID: "node", SourcePort: "success", TargetNodeID: "consumer"}, {SourceNodeID: "consumer", SourcePort: "success", TargetNodeID: "end"}}})
	if err != nil {
		t.Fatal(err)
	}
	d.Routes = routes
	c := coordinator(t, d)
	first, err := c.Run(t.Context(), r)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Values.CommittedOutputs) != 0 {
		t.Fatal("G9 mutated caller view")
	}
	returned["durationMs"] = 999
	if string(first.Outcome.Output) != `{"durationMs":7}` {
		t.Fatal("returned handler map mutated checked snapshot")
	}
	if _, err := d.Bindings.ResolveInputs(t.Context(), consumer, bindings.Values{}); err == nil {
		t.Fatal("unpublished output was visible")
	}
	var snapshot ir.Object
	if err := json.Unmarshal(first.Outcome.Output, &snapshot); err != nil {
		t.Fatal(err)
	}
	r.Values.CommittedOutputs["node"] = snapshot
	r.Ref.AttemptID = uuid.NewString()
	r.Ref.NodeID = consumer.ID
	r.Node = consumer
	r.ExpectedSequence = first.Sequence
	r.ExpectedDeviceStatus = constants.ExecutionRunning
	second, err := c.Run(t.Context(), r)
	if err != nil || string(second.Outcome.Output) != `{"durationMs":7}` || second.Sequence != 2 {
		t.Fatalf("G4 handoff: %+v %v", second, err)
	}
	assertStoredResult(t, repo, r, second)
}

func TestSQLiteConcurrentAndRepeatedBegin(t *testing.T) {
	r := requestFor("flow.start")
	repo, checkpoints, _ := storeFixture(t, r)
	entered, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	c := coordinator(t, dependencies(t, r, func(context.Context, registry.Invocation) (map[string]any, error) {
		calls.Add(1)
		close(entered)
		<-release
		return map[string]any{}, nil
	}, checkpoints))
	type reply struct {
		result Result
		err    error
	}
	done := make(chan reply, 1)
	go func() { result, err := c.Run(t.Context(), r); done <- reply{result, err} }()
	released, joined := false, false
	defer func() {
		if !released {
			close(release)
		}
		if !joined {
			select {
			case <-done:
			case <-time.After(time.Second):
				t.Error("attempt did not exit")
			}
		}
	}()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("handler did not enter")
	}
	for _, fresh := range []bool{false, true} {
		other := r
		if fresh {
			other.Ref.AttemptID = uuid.NewString()
		}
		got, err := c.Run(t.Context(), other)
		if !errors.Is(err, xerror.ErrExecutionStaleState) {
			t.Fatalf("competing begin: %+v %v", got, err)
		}
		assertUnreleased(t, got, false)
	}
	close(release)
	released = true
	winner := <-done
	joined = true
	if winner.err != nil || !winner.result.Finished || calls.Load() != 1 {
		t.Fatalf("winner: %+v calls=%d", winner, calls.Load())
	}
	assertStoredResult(t, repo, r, winner.result)
	got, err := c.Run(t.Context(), r)
	if !errors.Is(err, xerror.ErrExecutionStaleState) {
		t.Fatalf("repeated begin: %+v %v", got, err)
	}
	if len(storedAttempts(t, repo, r)) != 1 || calls.Load() != 1 {
		t.Fatal("duplicate dispatch/history")
	}
}

func TestSQLiteWriteFailuresStopPublication(t *testing.T) {
	for _, phase := range []string{"begin", "finish"} {
		t.Run(phase, func(t *testing.T) {
			r := requestFor("flow.start")
			repo, checkpoints, store := storeFixture(t, r)
			calls := 0
			trigger := "BEFORE INSERT ON node_attempts"
			if phase == "finish" {
				trigger = "BEFORE UPDATE ON node_attempts"
			}
			if _, err := store.DB().ExecContext(t.Context(), "CREATE TRIGGER fail_checkpoint "+trigger+" BEGIN SELECT RAISE(ABORT, 'test write fault'); END"); err != nil {
				t.Fatal(err)
			}
			c := coordinator(t, dependencies(t, r, func(context.Context, registry.Invocation) (map[string]any, error) {
				calls++
				return map[string]any{}, nil
			}, checkpoints))
			got, err := c.Run(t.Context(), r)
			if err == nil {
				t.Fatal("write failure accepted")
			}
			assertUnreleased(t, got, phase == "finish")
			rows := storedAttempts(t, repo, r)
			snapshot, readErr := repo.SnapshotByID(t.Context(), r.Ref.RunGroupID)
			if readErr != nil {
				t.Fatal(readErr)
			}
			if phase == "begin" {
				if calls != 0 || len(rows) != 0 || snapshot.Cursor != "2" {
					t.Fatalf("failed begin: calls=%d rows=%+v snapshot=%+v", calls, rows, snapshot)
				}
			} else {
				if calls != 1 || len(rows) != 1 || rows[0].Status != constants.ExecutionRunning || rows[0].Output != nil || snapshot.Cursor != "4" || !errors.Is(err, xerror.ErrCheckpointFatal) {
					t.Fatalf("failed finish: %+v %v rows=%+v snapshot=%+v", got, err, rows, snapshot)
				}
			}
		})
	}
}

type uncertainRepository struct {
	*repositories.ExecutionRepository
	at, writes, readbacks int
	commit                bool
}

func (r *uncertainRepository) WithCheckpointTx(ctx context.Context, operation func(execution.CheckpointTx) error) error {
	r.writes++
	if r.writes != r.at {
		return r.ExecutionRepository.WithCheckpointTx(ctx, operation)
	}
	err := r.ExecutionRepository.WithCheckpointTx(ctx, func(tx execution.CheckpointTx) error {
		if err := operation(tx); err != nil {
			return err
		}
		if !r.commit {
			return xerror.ErrExecutionCommitUnknown
		}
		return nil
	})
	if err != nil {
		return err
	}
	return xerror.ErrExecutionCommitUnknown
}
func (r *uncertainRepository) ReadCheckpoint(ctx context.Context, ref execution.AttemptRef) (execution.CheckpointState, int64, error) {
	r.readbacks++
	return r.ExecutionRepository.ReadCheckpoint(ctx, ref)
}

func (r *uncertainRepository) ReadReportCheckpoint(ctx context.Context, ref execution.AttemptRef) (execution.CheckpointState, int64, error) {
	r.readbacks++
	return r.ExecutionRepository.ReadReportCheckpoint(ctx, ref)
}

func TestSQLiteUncertainCommitReadback(t *testing.T) {
	for _, at := range []int{1, 2} {
		for _, commit := range []bool{false, true} {
			name := map[int]string{1: "begin", 2: "finish"}[at] + map[bool]string{false: "/rolled back", true: "/committed"}[commit]
			t.Run(name, func(t *testing.T) {
				r := requestFor("flow.start")
				repo, _, _ := storeFixture(t, r)
				uncertain := &uncertainRepository{ExecutionRepository: repo, at: at, commit: commit}
				checkpoints := services.NewCheckpointService(uncertain, nil)
				t.Cleanup(func() {
					if err := checkpoints.Shutdown(context.Background()); err != nil {
						t.Error(err)
					}
				})
				calls := 0
				c := coordinator(t, dependencies(t, r, func(context.Context, registry.Invocation) (map[string]any, error) {
					calls++
					return map[string]any{}, nil
				}, checkpoints))
				got, err := c.Run(t.Context(), r)
				if uncertain.readbacks != 1 {
					t.Fatalf("readbacks=%d", uncertain.readbacks)
				}
				if commit {
					if err != nil || calls != 1 || uncertain.writes != 2 {
						t.Fatalf("confirmed commit: %+v %v calls=%d writes=%d", got, err, calls, uncertain.writes)
					}
					assertStoredResult(t, repo, r, got)
				} else {
					if !errors.Is(err, xerror.ErrCheckpointFatal) || uncertain.writes != at {
						t.Fatalf("unknown commit: %+v %v writes=%d", got, err, uncertain.writes)
					}
					assertUnreleased(t, got, at == 2)
					want := 0
					if at == 2 {
						want = 1
					}
					if calls != want {
						t.Fatalf("unsafe calls=%d", calls)
					}
				}
			})
		}
	}
}

func TestSQLiteCancellationUsesBoundedFinish(t *testing.T) {
	for _, accepted := range []bool{false, true} {
		t.Run(map[bool]string{false: "unaccepted", true: "accepted"}[accepted], func(t *testing.T) {
			r := requestFor("flow.start")
			repo, checkpoints, _ := storeFixture(t, r)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			stopped := false
			r.Control = func() Control {
				return Control{GroupCancellation: accepted && stopped, ShutdownDeadline: time.Now().Add(time.Second)}
			}
			c := coordinator(t, dependencies(t, r, func(context.Context, registry.Invocation) (map[string]any, error) {
				stopped = true
				cancel()
				return map[string]any{}, nil
			}, checkpoints))
			got, err := c.Run(ctx, r)
			if accepted {
				if err != nil || got.Outcome.Status != constants.ExecutionCancelled {
					t.Fatalf("accepted: %+v %v", got, err)
				}
				assertStoredResult(t, repo, r, got)
			} else {
				if !errors.Is(err, context.Canceled) {
					t.Fatal(err)
				}
				assertUnreleased(t, got, true)
				rows := storedAttempts(t, repo, r)
				if len(rows) != 1 || rows[0].Status != constants.ExecutionRunning {
					t.Fatalf("unsettled history: %+v", rows)
				}
			}
		})
	}
}

// Finish twice simulates another caller finalizing the same active attempt
// before this caller obtains its own acknowledgement.
type duplicateFinish struct{ *services.CheckpointService }

func (d duplicateFinish) FinishAttempt(ctx context.Context, r execution.FinishAttemptRequest) (execution.CheckpointResult, error) {
	if _, err := d.CheckpointService.FinishAttempt(ctx, r); err != nil {
		return execution.CheckpointResult{}, err
	}
	return d.CheckpointService.FinishAttempt(ctx, r)
}
func TestSQLiteDuplicateFinishDoesNotReleaseProposedResult(t *testing.T) {
	r := requestFor("flow.start")
	repo, checkpoints, _ := storeFixture(t, r)
	got, err := coordinator(t, dependencies(t, r, emptyHandler, duplicateFinish{checkpoints})).Run(t.Context(), r)
	if !errors.Is(err, xerror.ErrAttemptInvalid) {
		t.Fatalf("duplicate finish: %+v %v", got, err)
	}
	assertUnreleased(t, got, true)
	rows := storedAttempts(t, repo, r)
	if len(rows) != 1 || rows[0].Status != constants.ExecutionSucceeded {
		t.Fatalf("duplicate changed durable history: %+v", rows)
	}
	events, err := repo.ReplayEvents(t.Context(), 0, constants.MaxEventPageSize)
	if err != nil {
		t.Fatal(err)
	}
	terminal := 0
	for _, event := range events.Events {
		if event.NodeAttemptID == r.Ref.AttemptID && strings.Contains(string(event.Payload), "SUCCEEDED") {
			terminal++
		}
	}
	if terminal != 1 {
		t.Fatalf("duplicate completion events=%d", terminal)
	}
}
func TestSQLiteExpiredShutdownDeadlineStopsFinish(t *testing.T) {
	r := requestFor("flow.start")
	repo, checkpoints, _ := storeFixture(t, r)
	r.Control = func() Control { return Control{ShutdownDeadline: time.Now().Add(-time.Second)} }
	got, err := coordinator(t, dependencies(t, r, emptyHandler, checkpoints)).Run(t.Context(), r)
	if !errors.Is(err, xerror.ErrCheckpointFatal) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expired finish: %+v %v", got, err)
	}
	assertUnreleased(t, got, true)
	rows := storedAttempts(t, repo, r)
	if len(rows) != 1 || rows[0].Status != constants.ExecutionRunning || rows[0].Output != nil {
		t.Fatalf("expired finish changed attempt: %+v", rows)
	}
}
