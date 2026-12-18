package api

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	artifactapi "github.com/A2MaTex/a2matex-runtime/internal/api/artifacts"
	attemptapi "github.com/A2MaTex/a2matex-runtime/internal/api/attempts"
	"github.com/A2MaTex/a2matex-runtime/internal/api/events"
	"github.com/A2MaTex/a2matex-runtime/internal/api/runs"
	"github.com/A2MaTex/a2matex-runtime/internal/api/workflowvalidation"
	"github.com/A2MaTex/a2matex-runtime/internal/auth"
	"github.com/A2MaTex/a2matex-runtime/internal/buildinfo"
	"github.com/A2MaTex/a2matex-runtime/internal/config"
	"github.com/A2MaTex/a2matex-runtime/internal/execution"
	"github.com/A2MaTex/a2matex-runtime/internal/execution/bindings"
	"github.com/A2MaTex/a2matex-runtime/internal/execution/invocation"
	"github.com/A2MaTex/a2matex-runtime/internal/execution/outputs"
	"github.com/A2MaTex/a2matex-runtime/internal/execution/runner"
	"github.com/A2MaTex/a2matex-runtime/internal/handlers/checkelement"
	"github.com/A2MaTex/a2matex-runtime/internal/handlers/end"
	"github.com/A2MaTex/a2matex-runtime/internal/handlers/readtext"
	"github.com/A2MaTex/a2matex-runtime/internal/handlers/registry"
	"github.com/A2MaTex/a2matex-runtime/internal/handlers/screenshot"
	"github.com/A2MaTex/a2matex-runtime/internal/handlers/setvariable"
	"github.com/A2MaTex/a2matex-runtime/internal/handlers/start"
	"github.com/A2MaTex/a2matex-runtime/internal/handlers/switcher"
	"github.com/A2MaTex/a2matex-runtime/internal/handlers/tap"
	"github.com/A2MaTex/a2matex-runtime/internal/platform/adb"
	"github.com/A2MaTex/a2matex-runtime/internal/services"
	"github.com/A2MaTex/a2matex-runtime/internal/services/eventdelivery"
	"github.com/A2MaTex/a2matex-runtime/internal/services/executionlifecycle"
	"github.com/A2MaTex/a2matex-runtime/internal/services/runadmission"
	"github.com/A2MaTex/a2matex-runtime/internal/validation/nodecontract"
	"github.com/A2MaTex/a2matex-runtime/internal/validation/runtimeir"
	validationservice "github.com/A2MaTex/a2matex-runtime/internal/validation/service"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
	"github.com/google/uuid"
)

const (
	t11Body   = "22222222-2222-4222-8222-222222222222"
	t11Switch = "33333333-3333-4333-8333-333333333333"
)

// Fixed-size maps are prepared before workers start. Pacing never catches up in
// bursts and never changes the production scheduler or handler.
type t11Device struct {
	mu          sync.Mutex
	next        map[string]time.Time
	period      time.Duration
	metrics     *t11Metrics
	dispatcher  *adb.Dispatcher
	pngs        [][]byte
	captures    atomic.Uint64
	missed      atomic.Uint64
	dispatches  atomic.Uint64
	queries     atomic.Uint64
	taps        map[string]uint64
	finishAfter uint64
	tapFault    func(context.Context, string) error
	query       func(context.Context, string, string, uint64) (adb.ElementQueryResult, error)
}

func (d *t11Device) Dispatch(ctx context.Context, serial string, command adb.DeviceCommand) error {
	defer d.metrics.record("adapter_dispatch", time.Now())
	if d.period > 0 {
		d.mu.Lock()
		now := time.Now()
		next := d.next[serial]
		if next.IsZero() {
			next = now
		}
		if now.Sub(next) >= d.period {
			d.missed.Add(uint64(now.Sub(next) / d.period))
			next = now
		}
		d.next[serial] = next.Add(d.period)
		d.mu.Unlock()
		timer := time.NewTimer(max(0, time.Until(next)))
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
		}
	}
	d.dispatches.Add(1)
	if d.dispatcher != nil {
		return d.dispatcher.Dispatch(ctx, serial, command)
	}
	if _, ok := command.(adb.TapCommand); !ok {
		return errors.New("controlled adapter received non-Tap command")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if d.tapFault != nil {
		if err := d.tapFault(ctx, serial); err != nil {
			return err
		}
	}
	d.mu.Lock()
	d.taps[serial]++
	d.mu.Unlock()
	return nil
}

func (d *t11Device) QueryElement(ctx context.Context, serial, selector string) (adb.ElementQueryResult, error) {
	defer d.metrics.record("adapter_query", time.Now())
	if err := ctx.Err(); err != nil {
		return adb.ElementQueryResult{}, err
	}
	d.queries.Add(1)
	d.mu.Lock()
	n := d.taps[serial]
	d.mu.Unlock()
	if d.query != nil {
		return d.query(ctx, serial, selector, n)
	}
	text := fmt.Sprintf("value-%d", n)
	if d.finishAfter > 0 && n >= d.finishAfter {
		text = "done"
	}
	return adb.ElementQueryResult{VisibleMatches: 1, Text: text}, nil
}
func (*t11Device) DefaultDisplaySize(context.Context, string) (adb.DisplaySize, error) {
	return adb.DisplaySize{}, errors.New("measurement expects absolute pixels")
}
func (*t11Device) SelectorPoint(context.Context, string, string) (adb.TapCommand, error) {
	return adb.TapCommand{}, errors.New("measurement does not bypass selector capture")
}
func (d *t11Device) CaptureScreenshot(ctx context.Context, _ string) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(d.pngs) == 0 {
		return nil, errors.New("controlled PNG missing")
	}
	n := d.captures.Add(1)
	return d.pngs[n%uint64(len(d.pngs))], nil
}
func (d *t11Device) rebase() {
	d.mu.Lock()
	defer d.mu.Unlock()
	for key := range d.next {
		d.next[key] = time.Time{}
	}
}

type t11Checkpoints struct {
	*services.CheckpointService
	metrics   *t11Metrics
	cycleNode string
}

func (c *t11Checkpoints) BeginAttempt(ctx context.Context, req execution.BeginAttemptRequest) (execution.CheckpointResult, error) {
	defer c.metrics.record("begin", time.Now())
	return c.CheckpointService.BeginAttempt(ctx, req)
}
func (c *t11Checkpoints) FinishAttempt(ctx context.Context, req execution.FinishAttemptRequest) (execution.CheckpointResult, error) {
	defer c.metrics.record("finish", time.Now())
	result, err := c.CheckpointService.FinishAttempt(ctx, req)
	if err == nil && result.Disposition == constants.CheckpointCommitted {
		c.metrics.mu.Lock()
		if req.Status == constants.ExecutionSucceeded {
			c.metrics.visits++
			if req.NodeID == c.cycleNode {
				c.metrics.cycles[req.DeviceExecutionID]++
			}
		}
		if req.PublisherMessage != nil {
			c.metrics.messages++
		}
		c.metrics.mu.Unlock()
	}
	return result, err
}

type t11LogWriter struct{ bytes atomic.Uint64 }

func (w *t11LogWriter) Write(p []byte) (int, error) { w.bytes.Add(uint64(len(p))); return len(p), nil }

type t11HTTPStatus struct {
	operation string
	got, want int
}

func (e *t11HTTPStatus) Error() string {
	return fmt.Sprintf("%s HTTP %d (expected %d)", e.operation, e.got, e.want)
}

type t11Fixture struct {
	*snapshotFixture
	lifetime        *executionlifecycle.Service
	retention       *services.EventRetention
	artifacts       *services.ArtifactService
	metrics         *t11Metrics
	device          *t11Device
	server          *httptest.Server
	client          *http.Client
	cancel          context.CancelFunc
	ctx             context.Context
	wg              sync.WaitGroup
	closed          sync.Once
	started         time.Time
	clockTicks      float64
	snapshot        execution.Snapshot
	graphHash       string
	logs            t11LogWriter
	reconnects      atomic.Uint64
	sqlite          t11SQLiteSettings
	request         runs.StartRequest
	profile         string
	messages        bool
	consumers       atomic.Int64
	publisherFrames atomic.Uint64
}

type t11Workload struct {
	source    []byte
	inputs    json.RawMessage
	messages  bool
	configure func(*t11Device)
}

func t11Require(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func newT11Fixture(t *testing.T, count int, body string, period time.Duration, android *t11Config, pngs [][]byte, workload ...t11Workload) *t11Fixture {
	t.Helper()
	f := &t11Fixture{snapshotFixture: snapshotStore(t, 1), metrics: newT11Metrics(), started: time.Now(), profile: "core"}
	t11Require(t, f.store.DB().QueryRowContext(t.Context(), "PRAGMA journal_mode").Scan(&f.sqlite.JournalMode))
	t11Require(t, f.store.DB().QueryRowContext(t.Context(), "PRAGMA synchronous").Scan(&f.sqlite.Synchronous))
	t11Require(t, f.store.DB().QueryRowContext(t.Context(), "PRAGMA page_size").Scan(&f.sqlite.PageSize))
	if f.sqlite.JournalMode != "wal" || f.sqlite.Synchronous != 2 {
		t.Fatal("measurement requires unchanged WAL/synchronous FULL")
	}
	deadline, ok := t.Deadline()
	if !ok {
		deadline = time.Now().Add(t11MaxSoak + t11SoakWarmup + 2*t11ShutdownTimeout)
	}
	ctx, cancel := context.WithDeadline(t.Context(), deadline.Add(-t11ShutdownTimeout))
	f.cancel, f.ctx = cancel, ctx
	f.device = &t11Device{next: make(map[string]time.Time, count), taps: make(map[string]uint64, count), period: period, metrics: f.metrics, pngs: pngs}
	cycleNode := t11Switch
	if len(workload) > 1 {
		t.Fatal("one measurement workload expected")
	}
	if len(workload) == 1 {
		f.profile, f.messages = "integrated", workload[0].messages
		cycleNode = t23Exit
		if workload[0].configure != nil {
			workload[0].configure(f.device)
		}
	}
	logger := slog.New(slog.NewJSONHandler(&f.logs, nil))
	repo := &t11Repository{f.repo, f.metrics}
	f.artifacts = services.NewArtifactService(f.store, f.repo, logger)
	t11Require(t, f.artifacts.Start(ctx))
	f.checkpoints = services.NewCheckpointService(repo, f.artifacts)
	f.lifetime = executionlifecycle.New(f.checkpoints)
	t11Require(t, f.lifetime.Start(ctx))
	f.retention = services.NewEventRetention(repo, f.artifacts, logger)
	t11Require(t, f.retention.Start(ctx))
	t.Cleanup(func() { f.close(t) })
	f.wg.Go(func() {
		if err := f.retention.Wait(); err != nil {
			f.metrics.fail(fmt.Errorf("maintenance stopped: %w", err))
		}
	})
	f.clockTicks = t11ClockTicks(ctx)
	serials := make([]string, count)
	for i := range serials {
		serials[i] = fmt.Sprintf("t11-device-%d", i+1)
	}
	var source services.DeviceInventorySource = &readyStartDevice{serials: serials}
	if android != nil {
		resolver := adb.NewResolver(config.ADBConfig{ExecutablePath: android.adbPath})
		f.device.dispatcher = adb.NewDispatcher(resolver)
		source, serials = resolver, []string{android.serial}
	}
	catalog, err := nodecontract.NewDefaultRegistry()
	t11Require(t, err)
	registrations := []registry.Registration{
		{Type: "flow.start", RuntimeHandler: "flow.start", Run: start.Invoke},
		{Type: "flow.end", RuntimeHandler: "flow.end", Run: end.Invoke},
		{Type: "flow.switch", RuntimeHandler: "flow.switch", Run: switcher.Invoke},
		{Type: "android.tap", RuntimeHandler: "android.tap", Run: tap.NewTap(f.device).Invoke},
		{Type: "android.screenshot", RuntimeHandler: "android.screenshot", Run: screenshot.NewScreenshot(f.device).Invoke},
	}
	if f.profile == "integrated" {
		registrations = append(registrations,
			registry.Registration{Type: "android.read_text", RuntimeHandler: "android.read_text", Run: readtext.NewReadText(f.device).Invoke},
			registry.Registration{Type: "android.check_element", RuntimeHandler: "android.check_element", Run: checkelement.NewCheckElement(f.device).Invoke},
			registry.Registration{Type: "flow.set_variable", RuntimeHandler: "flow.set_variable", Run: setvariable.Invoke})
	}
	handlers, err := registry.New(catalog, registrations)
	t11Require(t, err)
	validator, err := runtimeir.New(catalog, handlers, buildinfo.Current().Version)
	t11Require(t, err)
	resolver, err := bindings.New(catalog)
	t11Require(t, err)
	invoker, err := invocation.New(handlers)
	t11Require(t, err)
	out, err := outputs.New(catalog)
	t11Require(t, err)
	admission, err := runadmission.New(runadmission.Dependencies{Validator: validator, Preflight: services.NewDevicePreflight(source),
		Repository: f.repo, Lifecycle: f.lifetime, Runner: runner.Dependencies{Bindings: resolver, Invoker: invoker, Outputs: out,
			Checkpoints: &t11Checkpoints{CheckpointService: f.checkpoints, metrics: f.metrics, cycleNode: cycleNode}, Artifacts: f.artifacts}})
	t11Require(t, err)
	starter, err := runadmission.NewStarter(admission, f.lifetime)
	t11Require(t, err)
	session, err := auth.NewSession()
	t11Require(t, err)
	f.token = session.ConnectionToken()
	compiler := validationservice.New(catalog)
	f.router = newRouter(buildinfo.Current(), session, workflowvalidation.NewHandler(compiler), nil,
		runs.NewHandler(f.repo, starter, f.lifetime), attemptapi.NewHandler(f.repo), artifactapi.NewHandler(f.artifacts, logger),
		events.NewHandler(eventdelivery.New(f.repo), logger), handlers.SupportedNodes(), logger, nil, nil, nil, nil)
	// NewServer's default address is loopback. Do not inherit a user listener/store.
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	t11Require(t, err)
	f.server = &httptest.Server{Listener: listener, Config: &http.Server{Handler: f.router, ReadHeaderTimeout: t11RequestTimeout}}
	f.server.Start()
	f.client = &http.Client{Transport: &http.Transport{Proxy: nil, DialContext: (&net.Dialer{Timeout: t11RequestTimeout}).DialContext}}
	raw := t11Graph(body, 4)
	if android != nil {
		raw = t11GraphAt(body, 4, android.x, android.y)
	}
	compiled, err := compiler.Compile(raw, []byte("{\"type\":\"object\",\"properties\":{},\"required\":[],\"additionalProperties\":false}"))
	t11Require(t, err)
	inputs := json.RawMessage("{}")
	if len(workload) == 1 {
		raw, inputs = workload[0].source, workload[0].inputs
		t11Require(t, f.http(ctx, http.MethodPost, "/workflow-compilation", json.RawMessage(raw), &compiled, http.StatusOK, "compilation"))
	}
	hash := sha256.Sum256(raw)
	f.graphHash = hex.EncodeToString(hash[:])
	if compiled.Validation.Status != "VALID" {
		t.Fatalf("measurement graph: %+v", compiled.Validation)
	}
	request := runs.StartRequest{RequestID: uuid.NewString(), RuntimeIR: compiled.RuntimeIR}
	for _, serial := range serials {
		request.Devices = append(request.Devices, runs.StartDeviceInput{ADBSerial: serial, Inputs: inputs})
	}
	f.request = request
	t11Require(t, f.http(ctx, http.MethodPost, "/runs", request, &f.snapshot, http.StatusCreated, "admission"))
	return f
}

func t11Graph(body string, count int) []byte { return t11GraphAt(body, count, 100, 100) }
func t11GraphAt(body string, count, x, y int) []byte {
	const startID = "11111111-1111-4111-8111-111111111111"
	const endID = "44444444-4444-4444-8444-444444444444"
	rule := "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	node := func(id, kind string) map[string]any {
		return map[string]any{"id": id, "type": kind, "config": map[string]any{}, "bindings": map[string]any{},
			"retryPolicy": map[string]any{"maxAttempts": 1, "delayMs": 0}, "timeoutMs": 30000, "errorPolicy": "STOP", "editor": map[string]any{"x": 0, "y": 0}}
	}
	edgeIndex := 0
	edge := func(a, port, b string) map[string]any {
		edgeIndex++
		return map[string]any{"id": uuid.NewSHA1(uuid.NameSpaceOID, []byte(fmt.Sprintf("t11-edge-%d", edgeIndex))).String(), "sourceNodeId": a, "sourcePort": port, "targetNodeId": b}
	}
	startNode, endNode := node(startID, "flow.start"), node(endID, "flow.end")
	nodes := []map[string]any{startNode}
	edges := []map[string]any{}
	previous, port := startID, "success"
	for i := 0; i < count-2; i++ {
		id := t11Body
		if i == 1 {
			id = t11Switch
		}
		if i > 1 {
			id = uuid.NewSHA1(uuid.NameSpaceOID, []byte(fmt.Sprintf("t11-node-%d", i))).String()
		}
		kind := "flow.switch"
		if i == 0 {
			kind = body
		}
		n := node(id, kind)
		if kind == "flow.switch" {
			n["config"] = map[string]any{"rules": []any{map[string]any{"id": rule, "operator": "IS_TRUE"}}}
			n["bindings"] = map[string]any{"value": map[string]any{"kind": "LITERAL", "value": true}}
		}
		if kind == "android.tap" {
			n["config"] = map[string]any{"targetMode": "ABSOLUTE_PIXELS"}
			n["bindings"] = map[string]any{"x": map[string]any{"kind": "LITERAL", "value": x}, "y": map[string]any{"kind": "LITERAL", "value": y}}
		}
		if kind == "android.screenshot" {
			n["config"] = map[string]any{"targetMode": "FULL_SCREEN"}
		}
		nodes = append(nodes, n)
		edges = append(edges, edge(previous, port, id))
		if kind == "flow.switch" {
			edges = append(edges, edge(id, "default", endID))
			port = rule
		} else {
			port = "success"
		}
		previous = id
	}
	nodes = append(nodes, endNode)
	edges = append(edges, edge(previous, port, t11Body))
	if count == 500 { // 997 normal edges plus three legitimate error routes = 1,000.
		for i := 1; i <= 3; i++ {
			nodes[i]["errorPolicy"] = "ERROR_BRANCH"
			edges = append(edges, edge(nodes[i]["id"].(string), "error", endID))
		}
	}
	raw, err := json.Marshal(map[string]any{"schemaVersion": 1, "entryNodeId": startID, "nodes": nodes, "edges": edges})
	if err != nil {
		panic(err)
	} // Only static fixture values are encoded.
	return raw
}

func (f *t11Fixture) http(ctx context.Context, method, path string, body, out any, want int, metric string) error {
	ctx, cancel := context.WithTimeout(ctx, t11RequestTimeout)
	defer cancel()
	var data []byte
	if body != nil {
		var err error
		data, err = json.Marshal(body)
		if err != nil {
			return err
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, f.server.URL+"/api/v1"+path, bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+f.token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	started := time.Now()
	resp, err := f.client.Do(req)
	if err != nil {
		return fmt.Errorf("%s transport: %w", metric, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, t11ResponseLimit+1))
	f.metrics.record("http_"+metric, started)
	if err != nil {
		return err
	}
	if len(raw) > t11ResponseLimit {
		return fmt.Errorf("%s response exceeded bound", metric)
	}
	if resp.StatusCode != want {
		return &t11HTTPStatus{metric, resp.StatusCode, want}
	}
	if out != nil {
		return json.Unmarshal(raw, out)
	}
	return nil
}
func (f *t11Fixture) view(ctx context.Context) (execution.Snapshot, error) {
	var s execution.Snapshot
	err := f.http(ctx, http.MethodGet, "/runs/"+f.snapshot.RunGroup.ID, nil, &s, http.StatusOK, "snapshot")
	if err == nil && (s.RunGroup.Status == constants.ExecutionFailed || s.RunGroup.Status == constants.ExecutionInterrupted) {
		return s, fmt.Errorf("measurement execution became %s", s.RunGroup.Status)
	}
	return s, err
}
func (f *t11Fixture) action(ctx context.Context, action, status string) error {
	started := time.Now()
	if action == "RESUME" {
		f.device.rebase()
	}
	if err := f.http(ctx, http.MethodPost, "/runs/"+f.snapshot.RunGroup.ID+"/actions", runs.ActionRequest{Action: action}, nil, http.StatusAccepted, "action"); err != nil {
		return err
	}
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	for {
		view, err := f.view(ctx)
		if err != nil {
			return err
		}
		if view.RunGroup.Status == status {
			// Snapshot publication can precede clearing the pending control.
			// Duplicate acknowledgement has its own metric, not accepted-action latency.
			err := f.http(ctx, http.MethodPost, "/runs/"+f.snapshot.RunGroup.ID+"/actions", runs.ActionRequest{Action: action}, nil, http.StatusOK, "control_ack")
			if err == nil {
				f.metrics.record("settle_"+strings.ToLower(action), started)
				return nil
			}
			var response *t11HTTPStatus
			if !errors.As(err, &response) || (response.got != http.StatusAccepted && response.got != http.StatusConflict) {
				return err
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}
func (f *t11Fixture) observers(ctx context.Context, count int, slow bool) {
	for range count {
		f.consumers.Add(1)
		f.wg.Go(func() {
			defer f.consumers.Add(-1)
			cursor := ""
			for ctx.Err() == nil {
				req, err := http.NewRequestWithContext(ctx, http.MethodGet, f.server.URL+"/api/v1/events", nil)
				if err != nil {
					f.metrics.fail(err)
					return
				}
				req.Header.Set("Authorization", "Bearer "+f.token)
				req.Header.Set("Accept", "text/event-stream")
				if cursor != "" {
					req.Header.Set("Last-Event-ID", cursor)
				}
				resp, err := f.client.Do(req)
				if err != nil {
					if ctx.Err() == nil {
						f.metrics.fail(err)
					}
					return
				}
				expired := resp.StatusCode == http.StatusGone
				if !expired && resp.StatusCode != http.StatusOK {
					_ = resp.Body.Close()
					f.metrics.fail(fmt.Errorf("SSE HTTP %d", resp.StatusCode))
					return
				}
				if expired {
					_ = resp.Body.Close()
				} else {
					cursor, err = t11ReadEvents(ctx, resp.Body, slow, cursor, func(event execution.Event) {
						if event.Type == constants.EventPublisherMessage {
							f.publisherFrames.Add(1)
						}
						if at, parseErr := time.Parse(time.RFC3339Nano, event.OccurredAt); parseErr == nil {
							f.metrics.record("sse_delivery", at)
						}
					})
				}
				if ctx.Err() != nil {
					return
				}
				if !expired && (!slow || (!errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF))) {
					f.metrics.fail(fmt.Errorf("SSE ended unexpectedly: %w", err))
					return
				}
				view, err := f.view(ctx)
				if err != nil {
					f.metrics.fail(err)
					return
				}
				cursor = view.Cursor
				f.reconnects.Add(1)
				timer := time.NewTimer(constants.MaintenanceCatchUpInterval)
				select {
				case <-ctx.Done():
					timer.Stop()
					return
				case <-timer.C:
				}
			}
		})
	}
}

func t11ReadEvents(ctx context.Context, body io.ReadCloser, slow bool, cursor string, observe ...func(execution.Event)) (string, error) {
	defer body.Close()
	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 4096), constants.MaxEventBytes*2)
	previous, _ := strconv.ParseInt(cursor, 10, 64)
	frameCursor := ""
	for scanner.Scan() {
		if err := ctx.Err(); err != nil {
			return cursor, err
		}
		line := scanner.Text()
		if strings.HasPrefix(line, "id: ") {
			id, err := strconv.ParseInt(strings.TrimPrefix(line, "id: "), 10, 64)
			if err != nil || id <= previous {
				return cursor, errors.New("SSE cursor not strictly increasing")
			}
			previous = id
			frameCursor = strconv.FormatInt(id, 10)
		}
		if strings.HasPrefix(line, "data: ") {
			var event execution.Event
			if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &event); err != nil || event.Cursor != frameCursor {
				return cursor, errors.New("SSE data/cursor mismatch")
			}
			for _, callback := range observe {
				callback(event)
			}
			cursor = frameCursor
			if slow {
				timer := time.NewTimer(t11Period)
				select {
				case <-ctx.Done():
					timer.Stop()
					return cursor, ctx.Err()
				case <-timer.C:
				}
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return cursor, err
	}
	return cursor, io.EOF
}

func (f *t11Fixture) replayCheck(ctx context.Context) error {
	for _, expired := range []bool{true, false} {
		view, err := f.view(ctx)
		if err != nil {
			return err
		}
		cursor := view.Cursor
		if expired {
			cursor = "1"
		}
		streamCtx, cancel := context.WithTimeout(ctx, t11RequestTimeout)
		req, err := http.NewRequestWithContext(streamCtx, http.MethodGet, f.server.URL+"/api/v1/events", nil)
		if err != nil {
			cancel()
			return err
		}
		req.Header.Set("Authorization", "Bearer "+f.token)
		req.Header.Set("Accept", "text/event-stream")
		req.Header.Set("Last-Event-ID", cursor)
		resp, err := f.client.Do(req)
		if err != nil {
			cancel()
			return err
		}
		want := http.StatusOK
		if expired {
			want = http.StatusGone
		}
		_ = resp.Body.Close()
		cancel()
		if resp.StatusCode != want {
			return &t11HTTPStatus{"cursor expiry/reconnect", resp.StatusCode, want}
		}
	}
	return nil
}

func (f *t11Fixture) download(ctx context.Context, id, digest string) error {
	ctx, cancel := context.WithTimeout(ctx, t11RequestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, f.server.URL+"/api/v1/artifacts/"+id, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+f.token)
	resp, err := f.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return &t11HTTPStatus{"artifact", resp.StatusCode, http.StatusOK}
	}
	hash := sha256.New()
	n, err := io.Copy(hash, io.LimitReader(resp.Body, constants.MaxScreenshotBytes+1))
	if err != nil {
		return err
	}
	if n > constants.MaxScreenshotBytes || hex.EncodeToString(hash.Sum(nil)) != digest {
		return errors.New("artifact download size/digest mismatch")
	}
	return nil
}
func (f *t11Fixture) close(t *testing.T) {
	t.Helper()
	f.closed.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), t11ShutdownTimeout)
		defer cancel()
		deadline, _ := ctx.Deadline()
		f.lifetime.PrepareStop(constants.ExecutionStopIntentional, deadline)
		if err := f.lifetime.Shutdown(ctx); err != nil {
			t.Error("measurement lifecycle shutdown", err)
		}
		f.cancel()
		if f.server != nil {
			f.server.Close()
		}
		if f.client != nil {
			f.client.CloseIdleConnections()
		}
		if err := f.retention.Shutdown(ctx); err != nil {
			t.Error(err)
		}
		f.wg.Wait()
		if err := f.artifacts.Shutdown(ctx); err != nil {
			t.Error(err)
		}
	})
}
