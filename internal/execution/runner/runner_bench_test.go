package runner

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/A2MaTex/a2matex-runtime/internal/execution"
	"github.com/A2MaTex/a2matex-runtime/internal/execution/bindings"
	"github.com/A2MaTex/a2matex-runtime/internal/execution/invocation"
	"github.com/A2MaTex/a2matex-runtime/internal/execution/ir"
	"github.com/A2MaTex/a2matex-runtime/internal/execution/outputs"
	"github.com/A2MaTex/a2matex-runtime/internal/handlers/end"
	"github.com/A2MaTex/a2matex-runtime/internal/handlers/registry"
	"github.com/A2MaTex/a2matex-runtime/internal/handlers/start"
	"github.com/A2MaTex/a2matex-runtime/internal/handlers/switcher"
	"github.com/A2MaTex/a2matex-runtime/internal/handlers/tap"
	"github.com/A2MaTex/a2matex-runtime/internal/platform/adb"
	"github.com/A2MaTex/a2matex-runtime/internal/platform/processrunner"
	"github.com/A2MaTex/a2matex-runtime/internal/platform/sqlitestore"
	"github.com/A2MaTex/a2matex-runtime/internal/repositories"
	"github.com/A2MaTex/a2matex-runtime/internal/services"
	"github.com/A2MaTex/a2matex-runtime/internal/services/eventdelivery"
	"github.com/A2MaTex/a2matex-runtime/internal/validation"
	"github.com/A2MaTex/a2matex-runtime/internal/validation/nodecontract"
	"github.com/A2MaTex/a2matex-runtime/internal/validation/runtimeir"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
	"github.com/google/uuid"
)

const (
	baselinePairs   = 32
	baselineSamples = 4096
	baselineHelper  = "A2MATEX_T02_HELPER_PROCESS"
	baselineRule    = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
)

// This subprocess replaces Android with a portable successful local command.
// Its Go test-binary startup cost is measured, not presented as ADB latency.
func TestRunnerBaselineProcess(t *testing.T) {
	if os.Getenv(baselineHelper) == "1" {
		os.Exit(0)
	}
}

type baselineLatency struct {
	mu      sync.Mutex
	samples []time.Duration
	count   uint64
}

func (m *baselineLatency) add(start time.Time) {
	d := time.Since(start)
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.samples) < baselineSamples {
		m.samples = append(m.samples, d)
	} else {
		m.samples[m.count%baselineSamples] = d
	}
	m.count++
}

func (m *baselineLatency) report(b *testing.B, name string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.samples) == 0 {
		return
	}
	sorted := slices.Clone(m.samples)
	slices.Sort(sorted)
	b.ReportMetric(float64(sorted[(len(sorted)-1)*95/100])/float64(time.Microsecond), name+"-p95-us")
}

type baselineCheckpoints struct {
	*services.CheckpointService
	begin, finish baselineLatency
}

type baselineRepository struct {
	*repositories.ExecutionRepository
	transaction, body baselineLatency
}

func (r *baselineRepository) WithCheckpointTx(ctx context.Context, operation func(execution.CheckpointTx) error) error {
	defer r.transaction.add(time.Now())
	return r.ExecutionRepository.WithCheckpointTx(ctx, func(tx execution.CheckpointTx) error {
		defer r.body.add(time.Now())
		return operation(tx)
	})
}

func (s *baselineCheckpoints) BeginAttempt(ctx context.Context, req execution.BeginAttemptRequest) (execution.CheckpointResult, error) {
	defer s.begin.add(time.Now())
	return s.CheckpointService.BeginAttempt(ctx, req)
}

func (s *baselineCheckpoints) FinishAttempt(ctx context.Context, req execution.FinishAttemptRequest) (execution.CheckpointResult, error) {
	defer s.finish.add(time.Now())
	return s.CheckpointService.FinishAttempt(ctx, req)
}

type baselineDevice struct {
	executable string
	dispatch   baselineLatency
}

func (d *baselineDevice) Dispatch(ctx context.Context, _ string, command adb.DeviceCommand) error {
	defer d.dispatch.add(time.Now())
	if _, ok := command.(adb.TapCommand); !ok {
		return errors.New("baseline expected a typed Tap command")
	}
	if d.executable == "" {
		return ctx.Err()
	}
	result := processrunner.Run(ctx, d.executable, []string{"-test.run=^TestRunnerBaselineProcess$"}, time.Second)
	if result.Outcome != processrunner.Succeeded {
		return fmt.Errorf("baseline subprocess: %s", result.Outcome)
	}
	return nil
}

func (*baselineDevice) DefaultDisplaySize(context.Context, string) (adb.DisplaySize, error) {
	return adb.DisplaySize{}, errors.New("absolute-pixel baseline must not query display size")
}

func (*baselineDevice) SelectorPoint(context.Context, string, string) (adb.TapCommand, error) {
	return adb.TapCommand{}, errors.New("absolute-pixel baseline must not query selectors")
}

type baselineSink struct {
	delivered atomic.Uint64
	delivery  baselineLatency
}

func (s *baselineSink) Deliver(ctx context.Context, event execution.Event) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	stamp, err := time.Parse(constants.ExecutionTimestampLayout, event.OccurredAt)
	if err != nil {
		return err
	}
	s.delivery.add(stamp)
	s.delivered.Add(1)
	return nil
}
func (*baselineSink) Idle(ctx context.Context) error { return ctx.Err() }

// One operation is a new admitted acyclic run, not a loop iteration or HTTP call.
func BenchmarkRunnerBaseline(b *testing.B) {
	for _, tc := range []struct {
		name                 string
		devices, consumers   int
		subprocess, messages bool
	}{
		{"one", 1, 0, false, false},
		{"five", 5, 0, false, false},
		{"five_two_observers", 5, 2, false, false},
		{"one_subprocess", 1, 0, true, false},
		{"one_messages", 1, 0, false, true},
		{"one_observer", 1, 1, false, false},
		{"one_observer_messages", 1, 1, false, true},
	} {
		b.Run(tc.name, func(b *testing.B) {
			root := b.TempDir()
			b.Setenv("XDG_STATE_HOME", root)
			b.Setenv("LOCALAPPDATA", root)
			device := &baselineDevice{}
			if tc.subprocess {
				var err error
				device.executable, err = os.Executable()
				if err != nil {
					b.Fatal(err)
				}
				b.Setenv(baselineHelper, "1")
			}
			store := sqlitestore.New()
			if err := store.Start(b.Context()); err != nil {
				b.Fatal(err)
			}
			b.Cleanup(func() {
				if err := store.Shutdown(context.Background()); err != nil {
					b.Error(err)
				}
			})
			repo := &baselineRepository{ExecutionRepository: repositories.NewExecutionRepository(store)}
			checkpoints := &baselineCheckpoints{CheckpointService: services.NewCheckpointService(repo, nil)}
			b.Cleanup(func() { _ = checkpoints.Shutdown(context.Background()) })
			maintenance := services.NewEventRetention(repo, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
			if err := maintenance.Start(b.Context()); err != nil {
				b.Fatal(err)
			}
			b.Cleanup(func() {
				if err := maintenance.Shutdown(context.Background()); err != nil {
					b.Error(err)
				}
				if err := maintenance.Wait(); err != nil {
					b.Error(err)
				}
			})
			runner := baselineRunner(b, device, checkpoints, tc.messages)
			ctx, cancel := context.WithCancel(b.Context())
			var consumers sync.WaitGroup
			consumerErrors := make(chan error, tc.consumers)
			sink := &baselineSink{}
			b.Cleanup(func() { cancel(); consumers.Wait() })
			for range tc.consumers {
				session, err := eventdelivery.New(repo).Prepare(ctx, nil)
				if err != nil {
					b.Fatal(err)
				}
				consumers.Go(func() {
					_, err := session.Run(ctx, sink)
					if !errors.Is(err, context.Canceled) {
						consumerErrors <- err
					}
				})
			}
			var snapshot baselineLatency
			var before, after runtime.MemStats
			runtime.GC()
			runtime.ReadMemStats(&before)
			writtenBefore, ioAvailable := baselineWrittenBytes()
			b.ReportAllocs()
			for b.Loop() {
				group := uuid.NewString()
				members := make([]execution.AdmissionDevice, tc.devices)
				for i := range members {
					members[i] = execution.AdmissionDevice{DeviceExecutionID: uuid.NewString(), ADBSerial: fmt.Sprintf("emulator-%d", 5554+2*i), EntryNodeID: "start"}
				}
				admission, err := repo.Admit(ctx, execution.Admission{RunGroupID: group, RequestID: uuid.NewString(), Devices: members, Now: time.Now()})
				if err != nil || admission.Disposition != constants.AdmissionCreated {
					b.Fatalf("admission: %+v %v", admission, err)
				}
				var workers sync.WaitGroup
				failures := make(chan error, tc.devices)
				for _, member := range members {
					workers.Go(func() {
						state := &Continuation{}
						defer state.Close()
						result, err := runner.Run(ctx, Request{State: state, RunGroupID: group, DeviceExecutionID: member.DeviceExecutionID, ADBSerial: member.ADBSerial, WorkflowInputs: ir.Object{}})
						if err != nil || result.DeviceStatus != constants.ExecutionSucceeded {
							failures <- fmt.Errorf("runner status=%s error=%v", result.DeviceStatus, err)
						}
					})
				}
				workers.Wait()
				close(failures)
				for err := range failures {
					b.Fatal(err)
				}
				started := time.Now()
				view, err := repo.SnapshotByID(ctx, group)
				snapshot.add(started)
				if err != nil || view.RunGroup.Summary.Succeeded != tc.devices {
					b.Fatalf("snapshot: %+v %v", view.RunGroup, err)
				}
			}
			writtenAfter, ioAfterAvailable := baselineWrittenBytes()
			cancel()
			consumers.Wait()
			close(consumerErrors)
			for err := range consumerErrors {
				b.Fatalf("observer stopped before cancellation: %v", err)
			}
			if err := maintenance.Shutdown(context.Background()); err != nil {
				b.Fatal(err)
			}
			for {
				removed, err := repo.PruneEvents(b.Context(), constants.EventRetention, constants.EventPruneBatchSize)
				if err != nil {
					b.Fatal(err)
				}
				if removed == 0 {
					break
				}
			}
			var position execution.AttemptSweepPosition
			for {
				pruned, err := repo.PruneAttempts(b.Context(), position)
				if err != nil {
					b.Fatal(err)
				}
				if pruned.End {
					break
				}
				position = pruned.Next
			}
			runtime.GC()
			runtime.ReadMemStats(&after)
			checkpoints.begin.report(b, "begin")
			checkpoints.finish.report(b, "finish")
			repo.transaction.report(b, "transaction")
			repo.body.report(b, "sql-body")
			device.dispatch.report(b, "controlled-dispatch")
			snapshot.report(b, "snapshot-read")
			sink.delivery.report(b, "observer-delivery")
			visits := float64(b.N * tc.devices * (2*baselinePairs + 2))
			b.ReportMetric(visits/b.Elapsed().Seconds(), "visits/s")
			b.ReportMetric(float64(b.N*tc.devices*baselinePairs)/b.Elapsed().Seconds(), "controlled-taps/s")
			b.ReportMetric(float64(int64(after.HeapAlloc)-int64(before.HeapAlloc)), "live-heap-delta-B")
			b.ReportMetric(float64(before.HeapAlloc), "live-heap-before-B")
			b.ReportMetric(float64(after.HeapAlloc), "live-heap-after-B")
			b.ReportMetric(float64(sink.delivered.Load()), "observer-deliveries")
			if ioAvailable && ioAfterAvailable && writtenAfter >= writtenBefore {
				b.ReportMetric(float64(writtenAfter-writtenBefore), "process-write-B")
			}
			baselineStorage(b, store, b.N*tc.devices*(2*baselinePairs+2))
		})
	}
}

// Linux accounting is optional; other hosts still run the portable benchmark.
func baselineWrittenBytes() (uint64, bool) {
	raw, err := os.ReadFile("/proc/self/io")
	if err != nil {
		return 0, false
	}
	fields := strings.Fields(string(raw))
	for i := 0; i+1 < len(fields); i += 2 {
		if fields[i] == "write_bytes:" {
			n, err := strconv.ParseUint(fields[i+1], 10, 64)
			return n, err == nil
		}
	}
	return 0, false
}

func baselineRunner(b *testing.B, device *baselineDevice, checkpoints *baselineCheckpoints, messages bool) *Runner {
	b.Helper()
	catalog, err := nodecontract.NewDefaultRegistry()
	if err != nil {
		b.Fatal(err)
	}
	handlers, err := registry.New(catalog, []registry.Registration{
		{Type: "flow.start", RuntimeHandler: "flow.start", Run: start.Invoke},
		{Type: "flow.end", RuntimeHandler: "flow.end", Run: end.Invoke},
		{Type: "flow.switch", RuntimeHandler: "flow.switch", Run: switcher.Invoke},
		{Type: "android.tap", RuntimeHandler: "android.tap", Run: tap.NewTap(device).Invoke},
	})
	if err != nil {
		b.Fatal(err)
	}
	doc := baselineDocument()
	if messages {
		doc.MinimumRuntimeVersion = "0.3.0"
		for i := range doc.Nodes {
			doc.Nodes[i].Messages = &ir.NodeMessages{Success: "Step completed"}
		}
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		b.Fatal(err)
	}
	validator, err := runtimeir.New(catalog, handlers, "0.3.0")
	if err != nil {
		b.Fatal(err)
	}
	checked, err := validator.Validate(b.Context(), raw, []json.RawMessage{json.RawMessage(`{}`)})
	if err != nil || checked.Validation.Status != validation.StatusValid {
		b.Fatalf("baseline admission validation: %+v %v", checked.Validation, err)
	}
	b.Logf("acyclic graph sha256=%x nodes=%d bytes=%d", sha256.Sum256(raw), len(doc.Nodes), len(raw))
	resolver, err := bindings.New(catalog)
	if err != nil {
		b.Fatal(err)
	}
	output, err := outputs.New(catalog)
	if err != nil {
		b.Fatal(err)
	}
	invoke, err := invocation.New(handlers)
	if err != nil {
		b.Fatal(err)
	}
	runner, err := New(b.Context(), checked.Document, Dependencies{Bindings: resolver, Outputs: output, Invoker: invoke, Checkpoints: checkpoints})
	if err != nil {
		b.Fatal(err)
	}
	return runner
}

func baselineDocument() *ir.Document {
	doc := &ir.Document{FormatVersion: 1, MinimumRuntimeVersion: "0.1.0", Metadata: ir.Metadata{SourceGraphSchemaVersion: 1}, EntryNodeID: "start",
		InputSchema: json.RawMessage(`{"type":"object","properties":{},"required":[],"additionalProperties":false}`), RequiredCapabilities: []string{"android.device.control"}}
	node := func(id, kind string, config, inputs ir.Object) ir.Node {
		return ir.Node{ID: id, Type: kind, RuntimeHandler: kind, Config: config, Inputs: inputs, TimeoutMS: 30_000, RetryPolicy: ir.RetryPolicy{MaxAttempts: 1}, ErrorPolicy: constants.ErrorPolicyStop}
	}
	edge := func(from, port, to string) {
		doc.Edges = append(doc.Edges, ir.Edge{ID: fmt.Sprintf("e%d", len(doc.Edges)), SourceNodeID: from, SourcePort: port, TargetNodeID: to})
	}
	doc.Nodes = append(doc.Nodes, node("start", "flow.start", ir.Object{}, ir.Object{}))
	edge("start", "success", "tap0")
	for i := range baselinePairs {
		tapID, switchID := fmt.Sprintf("tap%d", i), fmt.Sprintf("switch%d", i)
		doc.Nodes = append(doc.Nodes,
			node(tapID, "android.tap", ir.Object{"targetMode": json.RawMessage(`"ABSOLUTE_PIXELS"`)}, ir.Object{"x": json.RawMessage(`{"source":"LITERAL","value":100}`), "y": json.RawMessage(`{"source":"LITERAL","value":100}`)}),
			node(switchID, "flow.switch", ir.Object{"rules": json.RawMessage(`[{"id":"` + baselineRule + `","operator":"IS_TRUE"}]`)}, ir.Object{"value": json.RawMessage(`{"source":"LITERAL","value":true}`)}))
		edge(tapID, "success", switchID)
		next := "end"
		if i+1 < baselinePairs {
			next = fmt.Sprintf("tap%d", i+1)
		}
		edge(switchID, baselineRule, next)
		edge(switchID, "default", "end")
	}
	doc.Nodes = append(doc.Nodes, node("end", "flow.end", ir.Object{}, ir.Object{}))
	return doc
}

func baselineStorage(b *testing.B, store *sqlitestore.Store, expectedAttempts int) {
	b.Helper()
	var attempts, events, pageSize, synchronous int
	var mode string
	if err := store.DB().QueryRowContext(b.Context(), "SELECT (SELECT count(*) FROM node_attempts), (SELECT count(*) FROM execution_events)").Scan(&attempts, &events); err != nil {
		b.Fatal(err)
	}
	if attempts <= 0 || attempts > expectedAttempts {
		b.Fatalf("retained attempt count %d, admitted %d", attempts, expectedAttempts)
	}
	for query, target := range map[string]*int{"PRAGMA page_size": &pageSize, "PRAGMA synchronous": &synchronous} {
		if err := store.DB().QueryRowContext(b.Context(), query).Scan(target); err != nil {
			b.Fatal(err)
		}
	}
	if synchronous != 2 {
		b.Fatal("baseline requires unchanged synchronous(FULL)")
	}
	if err := store.DB().QueryRowContext(b.Context(), "PRAGMA journal_mode").Scan(&mode); err != nil || mode != "wal" {
		b.Fatalf("baseline requires unchanged WAL: %s %v", mode, err)
	}
	var total int64
	for _, suffix := range []string{"", "-wal"} {
		info, err := os.Stat(filepath.Join(store.StateDirectory(), "execution.sqlite3"+suffix))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			b.Fatal(err)
		}
		if err == nil {
			total += info.Size()
		}
	}
	b.ReportMetric(float64(total), "db-wal-B")
	b.ReportMetric(float64(total)/float64(attempts), "db-wal-B/attempt")
	b.ReportMetric(float64(attempts), "retained-attempts")
	b.ReportMetric(float64(events), "retained-events")
	var eligible int
	const backlog = `SELECT count(*) FROM node_attempts a WHERE a.finished_at IS NOT NULL AND a.status <> 'RUNNING'
AND NOT EXISTS(SELECT 1 FROM execution_events e WHERE e.node_attempt_id=a.id)
AND NOT EXISTS(SELECT 1 FROM artifacts f WHERE f.attempt_id=a.id)
AND EXISTS(SELECT 1 FROM node_attempts newer WHERE newer.device_execution_id=a.device_execution_id AND newer.sequence>a.sequence)`
	if err := store.DB().QueryRowContext(b.Context(), backlog).Scan(&eligible); err != nil {
		b.Fatal(err)
	}
	b.ReportMetric(float64(eligible), "eligible-attempt-backlog")
	b.Logf("Go=%s GOMAXPROCS=%d SQLite=%s page_size=%d synchronous=%d; db+WAL is a final snapshot, not bytes written", runtime.Version(), runtime.GOMAXPROCS(0), mode, pageSize, synchronous)
}
