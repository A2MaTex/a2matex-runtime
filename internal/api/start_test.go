package api

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	attemptapi "github.com/A2MaTex/a2matex-runtime/internal/api/attempts"
	eventapi "github.com/A2MaTex/a2matex-runtime/internal/api/events"
	reportapi "github.com/A2MaTex/a2matex-runtime/internal/api/reports"
	"github.com/A2MaTex/a2matex-runtime/internal/api/runs"
	"github.com/A2MaTex/a2matex-runtime/internal/api/workflowvalidation"
	"github.com/A2MaTex/a2matex-runtime/internal/auth"
	"github.com/A2MaTex/a2matex-runtime/internal/buildinfo"
	"github.com/A2MaTex/a2matex-runtime/internal/execution"
	"github.com/A2MaTex/a2matex-runtime/internal/execution/bindings"
	"github.com/A2MaTex/a2matex-runtime/internal/execution/invocation"
	"github.com/A2MaTex/a2matex-runtime/internal/execution/ir"
	"github.com/A2MaTex/a2matex-runtime/internal/execution/outputs"
	"github.com/A2MaTex/a2matex-runtime/internal/execution/runner"
	"github.com/A2MaTex/a2matex-runtime/internal/handlers/delay"
	"github.com/A2MaTex/a2matex-runtime/internal/handlers/end"
	"github.com/A2MaTex/a2matex-runtime/internal/handlers/registry"
	"github.com/A2MaTex/a2matex-runtime/internal/handlers/savereport"
	"github.com/A2MaTex/a2matex-runtime/internal/handlers/setvariable"
	"github.com/A2MaTex/a2matex-runtime/internal/handlers/start"
	"github.com/A2MaTex/a2matex-runtime/internal/handlers/switcher"
	"github.com/A2MaTex/a2matex-runtime/internal/platform/adb"
	"github.com/A2MaTex/a2matex-runtime/internal/services"
	"github.com/A2MaTex/a2matex-runtime/internal/services/eventdelivery"
	"github.com/A2MaTex/a2matex-runtime/internal/services/executionlifecycle"
	"github.com/A2MaTex/a2matex-runtime/internal/services/runadmission"
	"github.com/A2MaTex/a2matex-runtime/internal/validation"
	"github.com/A2MaTex/a2matex-runtime/internal/validation/editorgraph"
	"github.com/A2MaTex/a2matex-runtime/internal/validation/nodecontract"
	"github.com/A2MaTex/a2matex-runtime/internal/validation/runtimeir"
	validationservice "github.com/A2MaTex/a2matex-runtime/internal/validation/service"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
)

type readyStartDevice struct {
	calls   atomic.Int32
	serials []string
	offline map[string]bool
}

func (s *readyStartDevice) Discover(context.Context) ([]adb.Endpoint, error) {
	s.calls.Add(1)
	serials := s.serials
	if serials == nil {
		serials = []string{"z-device"}
	}
	endpoints := make([]adb.Endpoint, len(serials))
	for i, serial := range serials {
		endpoints[len(serials)-1-i] = adb.Endpoint{ADBSerial: serial, State: adb.Connected}
	}
	return endpoints, nil
}
func (s *readyStartDevice) ProbeReadiness(_ context.Context, endpoint adb.Endpoint) (adb.Readiness, error) {
	if s.offline[endpoint.ADBSerial] {
		return adb.Readiness{ADBSerial: endpoint.ADBSerial, Reason: &adb.UnavailableReason{Code: constants.DeviceOffline, Message: "device is offline"}}, nil
	}
	return adb.Readiness{ADBSerial: endpoint.ADBSerial, Ready: true}, nil
}

type startFixture struct {
	*snapshotFixture
	lifetime     *executionlifecycle.Service
	request      runs.StartRequest
	delayStarted chan struct{}
	resume       chan struct{}
	entered      chan registry.Invocation
	delayCalls   atomic.Int32
	source       *readyStartDevice
	logs         bytes.Buffer
}

func TestLoopCompilationExecutionPauseResumeCancel(t *testing.T) {
	for _, name := range []string{"forever-delay", "forever-tap"} {
		t.Run(name, func(t *testing.T) { checkLoopAPIControls(t, name) })
	}
}

func TestPostDelayExampleCompileStartAndHistory(t *testing.T) {
	f := startStore(t)
	close(f.resume)
	data, err := os.ReadFile("../../examples/t13/compile-post-delay.json")
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/workflow-compilation", bytes.NewReader(data))
	req.Header.Set("Authorization", "Bearer "+f.token)
	req.Header.Set("Content-Type", "application/json")
	out := httptest.NewRecorder()
	f.router.ServeHTTP(out, req)
	var compiled validationservice.CompilationResult
	if err := json.Unmarshal(out.Body.Bytes(), &compiled); err != nil || out.Code != 200 || compiled.Validation.Status != validation.StatusValid {
		t.Fatal(out.Code, out.Body.String(), err)
	}
	f.request.RuntimeIR = compiled.RuntimeIR
	f.request.Devices[0].Inputs = json.RawMessage(`{}`)
	created := f.post(t, t.Context(), f.request, http.StatusCreated)
	final := f.settled(t, created.RunGroup.ID, constants.ExecutionSucceeded)
	page, err := f.repo.Attempts(t.Context(), final.DeviceExecutions[0].ID, 0, 100)
	if err != nil || len(page.Attempts) != 4 || f.delayCalls.Load() != 2 {
		t.Fatal(page, err)
	}
	for _, i := range []int{2, 3} {
		started, err := time.Parse(constants.ExecutionTimestampLayout, page.Attempts[i].StartedAt)
		if err != nil {
			t.Fatal(err)
		}
		finished, err := time.Parse(constants.ExecutionTimestampLayout, *page.Attempts[i-1].FinishedAt)
		if err != nil {
			t.Fatal(err)
		}
		if started.Sub(finished) < time.Second {
			t.Fatal("successor started before settling deadline", page)
		}
	}
	events, err := f.repo.ReplayEvents(t.Context(), 0, constants.MaxEventPageSize)
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, event := range events.Events {
		if event.RunGroupID == created.RunGroup.ID && event.Type == constants.EventAttemptStateChanged {
			count++
		}
	}
	if count != 8 {
		t.Fatal("post-delay added attempt events", count)
	}
}

func checkLoopAPIControls(t *testing.T, name string) {
	t.Helper()
	f := startStore(t)
	if version, valid := ir.CompareVersions(buildinfo.Current().Version, constants.RuntimeIRControlledLoopMinimumVersion); !valid || version < 0 {
		t.Fatal("loop execution build version is not advertised")
	}
	var fixture struct {
		EditorGraph json.RawMessage
		InputSchema json.RawMessage
	}
	raw, err := os.ReadFile("../../examples/t09/compile-" + name + ".json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	request := func(path string, body []byte) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+f.token)
		r.Header.Set("Content-Type", "application/json")
		out := httptest.NewRecorder()
		f.router.ServeHTTP(out, r)
		return out
	}
	validationBody, _ := json.Marshal(map[string]json.RawMessage{"editorGraph": fixture.EditorGraph})
	if out := request("/api/v1/workflow-validation", validationBody); out.Code != 200 || !strings.Contains(out.Body.String(), `"status":"VALID"`) {
		t.Fatal(out.Code, out.Body.String())
	}
	compileBody, _ := json.Marshal(map[string]json.RawMessage{"editorGraph": fixture.EditorGraph, "inputSchema": fixture.InputSchema})
	out := request("/api/v1/workflow-compilation", compileBody)
	var compiled validationservice.CompilationResult
	if err := json.Unmarshal(out.Body.Bytes(), &compiled); err != nil || out.Code != 200 || compiled.Validation.Status != "VALID" {
		t.Fatal(out.Code, out.Body.String(), err)
	}
	f.request.RuntimeIR = compiled.RuntimeIR
	f.request.Devices[0].Inputs = []byte(`{"iterationDelayMs":5}`)
	close(f.resume)
	created := f.post(t, t.Context(), f.request, http.StatusCreated)
	awaitCalls := func(want int32) {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		for f.delayCalls.Load() < want {
			if time.Now().After(deadline) {
				t.Fatal("loop did not progress", f.delayCalls.Load())
			}
			time.Sleep(time.Millisecond)
		}
	}
	awaitCalls(4)
	id := created.RunGroup.ID
	runAction(t, f, id, "PAUSE", http.StatusAccepted)
	f.settled(t, id, constants.ExecutionPaused)
	deadline := time.Now().Add(time.Second)
	for actionStatus(f, id, "PAUSE").Code != http.StatusOK {
		if time.Now().After(deadline) {
			t.Fatal("pause acknowledgement missing")
		}
		time.Sleep(time.Millisecond)
	}
	paused := f.delayCalls.Load()
	time.Sleep(15 * time.Millisecond)
	if f.delayCalls.Load() != paused {
		t.Fatal("paused loop dispatched")
	}
	runAction(t, f, id, "RESUME", http.StatusAccepted)
	awaitCalls(paused + 2)
	runAction(t, f, id, "CANCEL", http.StatusAccepted)
	final := f.settled(t, id, constants.ExecutionCancelled)
	if final.DeviceExecutions[0].ID != created.DeviceExecutions[0].ID {
		t.Fatal("controls recreated execution")
	}
	page, err := f.repo.Attempts(t.Context(), final.DeviceExecutions[0].ID, 0, constants.MaxAttemptPageSize)
	if err != nil || len(page.Attempts) < 10 {
		t.Fatal(page, err)
	}
	seen := make(map[string]bool)
	for i, attempt := range page.Attempts {
		if attempt.Sequence != int64(i+1) || attempt.AttemptNumber != 1 || seen[attempt.ID] || attempt.Status == constants.ExecutionRunning {
			t.Fatal("loop identity/settlement", page)
		}
		seen[attempt.ID] = true
	}
	info := httptest.NewRequest(http.MethodGet, "/api/v1/runtime-info", nil)
	info.Header.Set("Authorization", "Bearer "+f.token)
	out = httptest.NewRecorder()
	f.router.ServeHTTP(out, info)
	versionJSON, _ := json.Marshal(buildinfo.Current().Version)
	if out.Code != 200 || !strings.Contains(out.Body.String(), `"runtimeVersion":`+string(versionJSON)) {
		t.Fatal("loop version advertisement", out.Code, out.Body.String())
	}
}

func startStore(t *testing.T, tapHandlers ...registry.Handler) *startFixture {
	t.Helper()
	f := &startFixture{snapshotFixture: snapshotStore(t, 1), delayStarted: make(chan struct{}), resume: make(chan struct{}), source: &readyStartDevice{}}
	f.lifetime = executionlifecycle.New(f.checkpoints)
	if err := f.lifetime.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		deadline, _ := ctx.Deadline()
		f.lifetime.PrepareStop(constants.ExecutionStopIntentional, deadline)
		if err := f.lifetime.Shutdown(ctx); err != nil {
			t.Error(err)
		}
	})
	catalog, err := nodecontract.NewDefaultRegistry()
	if err != nil {
		t.Fatal(err)
	}
	var once sync.Once
	delayRun := func(ctx context.Context, call registry.Invocation) (map[string]any, error) {
		f.delayCalls.Add(1)
		if f.entered != nil {
			f.entered <- call
		}
		once.Do(func() { close(f.delayStarted) })
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-f.resume:
		}
		return delay.Invoke(ctx, call)
	}
	// Controlled Tap observations only; API tests never send an Android command.
	tapRun := registry.Handler(func(context.Context, registry.Invocation) (map[string]any, error) { return map[string]any{}, nil })
	if len(tapHandlers) > 0 {
		tapRun = tapHandlers[0]
	}
	handlers, err := registry.New(catalog, []registry.Registration{{Type: "flow.start", RuntimeHandler: "flow.start", Run: start.Invoke}, {Type: "flow.delay", RuntimeHandler: "flow.delay", Run: delayRun}, {Type: "flow.end", RuntimeHandler: "flow.end", Run: end.Invoke}, {Type: constants.SwitchNodeType, RuntimeHandler: constants.SwitchNodeType, Run: switcher.Invoke}, {Type: constants.SetVariableNodeType, RuntimeHandler: constants.SetVariableNodeType, Run: setvariable.Invoke}, {Type: "android.tap", RuntimeHandler: "android.tap", Run: tapRun}, {Type: constants.SaveReportNodeType, RuntimeHandler: constants.SaveReportNodeType, Run: savereport.Invoke}})
	if err != nil {
		t.Fatal(err)
	}
	validator, err := runtimeir.New(catalog, handlers, buildinfo.Current().Version)
	if err != nil {
		t.Fatal(err)
	}
	resolver, err := bindings.New(catalog)
	if err != nil {
		t.Fatal(err)
	}
	invoker, err := invocation.New(handlers)
	if err != nil {
		t.Fatal(err)
	}
	output, err := outputs.New(catalog)
	if err != nil {
		t.Fatal(err)
	}
	admission, err := runadmission.New(runadmission.Dependencies{Validator: validator, Preflight: services.NewDevicePreflight(f.source), Repository: f.repo, Lifecycle: f.lifetime, Runner: runner.Dependencies{Bindings: resolver, Invoker: invoker, Outputs: output, Checkpoints: f.checkpoints}})
	if err != nil {
		t.Fatal(err)
	}
	starter, err := runadmission.NewStarter(admission, f.lifetime)
	if err != nil {
		t.Fatal(err)
	}
	session, err := auth.NewSession()
	if err != nil {
		t.Fatal(err)
	}
	f.token = session.ConnectionToken()
	f.router = newRouter(buildinfo.Current(), session, workflowvalidation.NewHandler(validationservice.New(catalog)), nil,
		runs.NewHandler(f.repo, starter, f.lifetime), attemptapi.NewHandler(f.repo), nil, eventapi.NewHandler(eventdelivery.New(f.repo), slog.New(slog.NewJSONHandler(&f.logs, nil))), handlers.SupportedNodes(), slog.New(slog.NewJSONHandler(&f.logs, nil)), nil, nil, nil, reportapi.NewHandler(services.NewReportService(f.repo)))
	raw, err := os.ReadFile("../execution/runner/testdata/workflow.json")
	if err != nil {
		t.Fatal(err)
	}
	f.request = runs.StartRequest{RequestID: uuid.NewString(), RuntimeIR: raw, Devices: []runs.StartDeviceInput{{ADBSerial: "z-device", Inputs: json.RawMessage(`{"duration":1}`)}}}
	return f
}

func (f *startFixture) post(t *testing.T, ctx context.Context, request runs.StartRequest, status int) execution.Snapshot {
	t.Helper()
	body, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/v1/runs", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+f.token)
	r := httptest.NewRecorder()
	f.router.ServeHTTP(r, req)
	if r.Code != status || r.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("start HTTP: %d %s", r.Code, r.Body.String())
	}
	var snapshot execution.Snapshot
	if status == 200 || status == 201 {
		if err := json.Unmarshal(r.Body.Bytes(), &snapshot); err != nil {
			t.Fatal(err)
		}
	}
	return snapshot
}

func (f *startFixture) waitDelay(t *testing.T) {
	t.Helper()
	select {
	case <-f.delayStarted:
	case <-time.After(time.Second):
		t.Fatal("delay did not start")
	}
}
func (f *startFixture) settled(t *testing.T, id string, status string) execution.Snapshot {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for {
		snapshot, err := f.repo.SnapshotByID(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if snapshot.RunGroup.Status == status {
			return snapshot
		}
		select {
		case <-tick.C:
		case <-ctx.Done():
			t.Fatalf("did not settle as %s: %+v", status, snapshot)
		}
	}
}

func TestSwitchCompileStartAndObserveBranches(t *testing.T) {
	f := startStore(t)
	close(f.resume)
	infoRequest := httptest.NewRequest(http.MethodGet, "/api/v1/runtime-info", nil)
	infoRequest.Header.Set("Authorization", "Bearer "+f.token)
	infoResponse := httptest.NewRecorder()
	f.router.ServeHTTP(infoResponse, infoRequest)
	if infoResponse.Code != http.StatusOK || !strings.Contains(infoResponse.Body.String(), `{"type":"flow.switch","runtimeHandler":"flow.switch"}`) {
		t.Fatalf("Switch capability missing: %s", infoResponse.Body.String())
	}
	raw, err := os.ReadFile("../../examples/g15/switch-score.json")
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
	// Keep the human-readable example's real delays, but shorten this integration check.
	for i := range example.EditorGraph.Nodes {
		if example.EditorGraph.Nodes[i].Type == "flow.delay" {
			example.EditorGraph.Nodes[i].Bindings["durationMs"] = []byte(`{"kind":"LITERAL","value":0}`)
		}
	}
	compile := func() json.RawMessage {
		t.Helper()
		body, err := json.Marshal(example)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "/api/v1/workflow-compilation", bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+f.token)
		req.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		f.router.ServeHTTP(response, req)
		var result validationservice.CompilationResult
		if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		if response.Code != http.StatusOK || result.Validation.Status != "VALID" || len(result.RuntimeIR) == 0 {
			t.Fatalf("compilation: %d %s", response.Code, response.Body.String())
		}
		return result.RuntimeIR
	}
	f.request.RuntimeIR = compile()
	for _, tc := range []struct{ score, branch string }{{"30", "low_wait"}, {"75", "middle_wait"}, {"150", "high_wait"}} {
		f.request.RequestID = uuid.NewString()
		f.request.Devices[0].Inputs = []byte(`{"score":` + tc.score + `}`)
		created := f.post(t, t.Context(), f.request, http.StatusCreated)
		terminal := f.settled(t, created.RunGroup.ID, constants.ExecutionSucceeded)
		page, err := f.repo.Attempts(t.Context(), terminal.DeviceExecutions[0].ID, 0, constants.MaxAttemptPageSize)
		if err != nil || len(page.Attempts) != 4 {
			t.Fatalf("attempts: %+v %v", page, err)
		}
		for i, id := range []string{"start", "check_score", tc.branch, "end"} {
			if page.Attempts[i].NodeID != id || page.Attempts[i].Status != constants.ExecutionSucceeded {
				t.Fatalf("unexpected attempt: %+v", page.Attempts[i])
			}
		}
		if string(page.Attempts[1].Output) != "{}" {
			t.Fatal("Switch exposed route metadata as output")
		}
		req := httptest.NewRequest(http.MethodGet, "/api/v1/runs/"+created.RunGroup.ID, nil)
		req.Header.Set("Authorization", "Bearer "+f.token)
		response := httptest.NewRecorder()
		f.router.ServeHTTP(response, req)
		if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"status":"SUCCEEDED"`) {
			t.Fatalf("snapshot: %d %s", response.Code, response.Body.String())
		}
		if replay := f.post(t, t.Context(), f.request, http.StatusOK); replay.RunGroup.ID != created.RunGroup.ID {
			t.Fatal("Switch replay created another execution")
		}
	}
	if f.delayCalls.Load() != 3 {
		t.Fatal("unselected branch or replay executed a delay")
	}
	// The same IDs/edges remain valid after changing rule priority.
	var rules []json.RawMessage
	if err := json.Unmarshal(example.EditorGraph.Nodes[1].Config["rules"], &rules); err != nil {
		t.Fatal(err)
	}
	rules[0], rules[1] = rules[1], rules[0]
	example.EditorGraph.Nodes[1].Config["rules"], err = json.Marshal(rules)
	if err != nil {
		t.Fatal(err)
	}
	f.request.RuntimeIR = compile()
	f.request.RequestID = uuid.NewString()
	f.request.Devices[0].Inputs = []byte(`{"score":30}`)
	created := f.post(t, t.Context(), f.request, http.StatusCreated)
	terminal := f.settled(t, created.RunGroup.ID, constants.ExecutionSucceeded)
	page, err := f.repo.Attempts(t.Context(), terminal.DeviceExecutions[0].ID, 0, constants.MaxAttemptPageSize)
	if err != nil || len(page.Attempts) != 4 || page.Attempts[2].NodeID != "middle_wait" {
		t.Fatalf("reordered rules: %+v %v", page, err)
	}
	// G18 supplies an empty live store, so a missing key follows the error edge.
	example.EditorGraph.Nodes[1].ErrorPolicy = constants.ErrorPolicyErrorBranch
	example.EditorGraph.Nodes[1].Bindings["db505e3c-49b6-47e5-bd5d-f2a935bef173"] = []byte(`{"kind":"FLOW_VARIABLE","name":"threshold"}`)
	example.EditorGraph.Edges = append(example.EditorGraph.Edges, editorgraph.Edge{
		ID: "error_edge", SourceNodeID: "check_score", SourcePort: constants.NodeErrorPort, TargetNodeID: "end",
	})
	f.request.RuntimeIR = compile()
	f.request.RequestID = uuid.NewString()
	created = f.post(t, t.Context(), f.request, http.StatusCreated)
	terminal = f.settled(t, created.RunGroup.ID, constants.ExecutionSucceeded)
	page, err = f.repo.Attempts(t.Context(), terminal.DeviceExecutions[0].ID, 0, constants.MaxAttemptPageSize)
	if err != nil || len(page.Attempts) != 3 || page.Attempts[1].Status != constants.ExecutionFailed || page.Attempts[2].NodeID != "end" {
		t.Fatalf("missing-variable error branch: %+v %v", page, err)
	}
	if !strings.Contains(string(page.Attempts[1].Error), constants.CommandInputUnsupported) || page.Attempts[1].Output != nil || f.delayCalls.Load() != 4 {
		t.Fatal("failed Switch retried, exposed output, or dispatched a normal branch")
	}
	if strings.Contains(f.logs.String(), f.token) || strings.Contains(f.logs.String(), `"score":`) {
		t.Fatal("Switch leaked credentials or inputs")
	}
}

func TestStartHTTPExecutesOnceAndSurvivesRequestCancellation(t *testing.T) {
	f := startStore(t)
	ctx, cancel := context.WithCancel(t.Context())
	created := f.post(t, ctx, f.request, 201)
	cancel()
	f.waitDelay(t)
	if created.RunGroup.RequestID != f.request.RequestID {
		t.Fatal("request identity")
	}
	replay := f.request
	replay.RuntimeIR = json.RawMessage(`{}`)
	replay.Devices = []runs.StartDeviceInput{}
	if got := f.post(t, t.Context(), replay, 200); got.RunGroup.ID != created.RunGroup.ID {
		t.Fatal("replay created another group")
	}
	other := f.request
	other.RequestID = uuid.NewString()
	f.post(t, t.Context(), other, 409)
	close(f.resume)
	finished := f.settled(t, created.RunGroup.ID, constants.ExecutionSucceeded)
	if finished.RunGroup.Summary.Succeeded != 1 || finished.DeviceExecutions[0].NextNodeID != nil || f.delayCalls.Load() != 2 {
		t.Fatalf("result: %+v calls=%d", finished, f.delayCalls.Load())
	}
	before := f.counts(t)
	f.post(t, t.Context(), replay, 200)
	if after := f.counts(t); after != before || after != [4]int{1, 1, 4, 16} {
		t.Fatalf("settled counts before=%v after=%v", before, after)
	}
	if strings.Contains(f.logs.String(), f.token) || strings.Contains(f.logs.String(), "z-device") || strings.Contains(f.logs.String(), `"duration":`) {
		t.Fatal("request log disclosure")
	}
}

func TestStartHTTPRejectsDuplicateDevicesAndSemanticErrorsBeforeWriting(t *testing.T) {
	f := startStore(t)
	multi := f.request
	multi.Devices = append(append([]runs.StartDeviceInput{}, multi.Devices...), f.request.Devices[0])
	f.post(t, t.Context(), multi, 400)
	if f.source.calls.Load() != 0 {
		t.Fatal("duplicate selection reached ADB")
	}
	invalid := f.request
	invalid.RuntimeIR = json.RawMessage(`{}`)
	f.post(t, t.Context(), invalid, 422)
	if got := f.counts(t); got != [4]int{} {
		t.Fatalf("rejection wrote data: %v", got)
	}
	// Authentication precedes even invalid JSON and cannot trigger discovery.
	r := httptest.NewRecorder()
	f.router.ServeHTTP(r, httptest.NewRequest(http.MethodPost, "/api/v1/runs", strings.NewReader("invalid")))
	if r.Code != 401 || f.source.calls.Load() != 0 {
		t.Fatal("unauthenticated start reached admission")
	}
}

func TestStartHTTPConsecutiveGroupsRetainHistoricalReplay(t *testing.T) {
	f := startStore(t)
	first := f.post(t, t.Context(), f.request, 201)
	f.waitDelay(t)
	close(f.resume)
	f.settled(t, first.RunGroup.ID, constants.ExecutionSucceeded)
	next := f.request
	next.RequestID = uuid.NewString()
	second := f.post(t, t.Context(), next, 201)
	if second.RunGroup.ID == first.RunGroup.ID {
		t.Fatal("new request reused historical group")
	}
	f.settled(t, second.RunGroup.ID, constants.ExecutionSucceeded)
	before := f.counts(t)
	if replay := f.post(t, t.Context(), f.request, 200); replay.RunGroup.ID != first.RunGroup.ID {
		t.Fatal("historical replay changed group ownership")
	}
	if after := f.counts(t); after != before || after != [4]int{2, 2, 8, 32} || f.delayCalls.Load() != 4 {
		t.Fatalf("consecutive groups/replay: before=%v after=%v calls=%d", before, after, f.delayCalls.Load())
	}
}

func TestStartHTTPIntentionalStopCancelsActiveAttempt(t *testing.T) {
	f := startStore(t)
	created := f.post(t, t.Context(), f.request, 201)
	f.waitDelay(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	deadline, _ := ctx.Deadline()
	f.lifetime.PrepareStop(constants.ExecutionStopIntentional, deadline)
	if err := f.lifetime.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	snapshot, err := f.repo.SnapshotByID(t.Context(), created.RunGroup.ID)
	if err != nil || snapshot.RunGroup.Status != constants.ExecutionCancelled || f.delayCalls.Load() != 1 {
		t.Fatalf("shutdown: %+v %v", snapshot, err)
	}
	var count int
	if err := f.store.DB().QueryRow("SELECT count(*) FROM node_attempts WHERE status='CANCELLED'").Scan(&count); err != nil || count != 1 {
		t.Fatalf("cancelled attempt=%d err=%v", count, err)
	}
}

func TestConcurrentStartHTTPDispatchesOneWorker(t *testing.T) {
	f := startStore(t)
	body, err := json.Marshal(f.request)
	if err != nil {
		t.Fatal(err)
	}
	const requests = 8
	results := make(chan *httptest.ResponseRecorder, requests)
	gate := make(chan struct{})
	for range requests {
		go func() {
			<-gate
			req := httptest.NewRequest(http.MethodPost, "/api/v1/runs", bytes.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer "+f.token)
			r := httptest.NewRecorder()
			f.router.ServeHTTP(r, req)
			results <- r
		}()
	}
	close(gate)
	created, id := 0, ""
	for range requests {
		select {
		case r := <-results:
			if r.Code == 201 {
				created++
			} else if r.Code != 200 {
				t.Fatalf("concurrent start: %d %s", r.Code, r.Body.String())
			}
			var s execution.Snapshot
			if err := json.Unmarshal(r.Body.Bytes(), &s); err != nil {
				t.Fatal(err)
			}
			if id == "" {
				id = s.RunGroup.ID
			} else if id != s.RunGroup.ID {
				t.Fatal("duplicate group identity")
			}
		case <-time.After(2 * time.Second):
			t.Fatal("concurrent start did not complete")
		}
	}
	f.waitDelay(t)
	if created != 1 || f.delayCalls.Load() != 1 {
		t.Fatalf("creators=%d dispatches=%d", created, f.delayCalls.Load())
	}
	close(f.resume)
	f.settled(t, id, constants.ExecutionSucceeded)
}

func TestCallAPICompileAndAdmissionWithoutHandler(t *testing.T) {
	f := startStore(t)
	raw, err := os.ReadFile("../validation/testdata/call-api-parity.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct{ EditorGraph, InputSchema json.RawMessage }
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	// Transport uses the documented lower-camel keys.
	body, _ := json.Marshal(map[string]json.RawMessage{"editorGraph": fixture.EditorGraph, "inputSchema": fixture.InputSchema})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/workflow-compilation", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+f.token)
	req.Header.Set("Content-Type", "application/json")
	out := httptest.NewRecorder()
	f.router.ServeHTTP(out, req)
	var compiled validationservice.CompilationResult
	if out.Code != 200 || json.Unmarshal(out.Body.Bytes(), &compiled) != nil || compiled.Validation.Status != "VALID" {
		t.Fatal(out.Code, out.Body.String())
	}
	counts := func() []int {
		values := make([]int, 3)
		for i, table := range []string{"run_groups", "device_executions", "node_attempts"} {
			if err := f.store.DB().QueryRowContext(t.Context(), "SELECT COUNT(*) FROM "+table).Scan(&values[i]); err != nil {
				t.Fatal(err)
			}
		}
		return values
	}
	before := counts()
	request := runs.StartRequest{RequestID: uuid.NewString(), RuntimeIR: compiled.RuntimeIR, Devices: []runs.StartDeviceInput{{ADBSerial: "z-device", Inputs: json.RawMessage(`{"quantity":2,"deviceName":"test","apiToken":"private-test-token"}`)}}}
	raw, _ = json.Marshal(request)
	req = httptest.NewRequest(http.MethodPost, "/api/v1/runs", bytes.NewReader(raw))
	req.Header.Set("Authorization", "Bearer "+f.token)
	req.Header.Set("Content-Type", "application/json")
	out = httptest.NewRecorder()
	f.router.ServeHTTP(out, req)
	if out.Code != 422 || !strings.Contains(out.Body.String(), "RUNTIME_INCOMPATIBLE") || !strings.Contains(out.Body.String(), "NODE_RUNTIME_HANDLER_UNAVAILABLE") {
		t.Fatal(out.Code, out.Body.String())
	}
	if !reflect.DeepEqual(before, counts()) || f.source.calls.Load() != 0 || f.delayCalls.Load() != 0 {
		t.Fatal("rejection caused execution work")
	}
	req = httptest.NewRequest(http.MethodGet, "/api/v1/runtime-info", nil)
	req.Header.Set("Authorization", "Bearer "+f.token)
	out = httptest.NewRecorder()
	f.router.ServeHTTP(out, req)
	if strings.Contains(out.Body.String(), "network.http.request") {
		t.Fatal("unimplemented handler advertised")
	}
}
