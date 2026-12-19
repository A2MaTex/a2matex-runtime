package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/A2MaTex/a2matex-runtime/internal/execution"
	"github.com/A2MaTex/a2matex-runtime/internal/platform/adb"
	"github.com/A2MaTex/a2matex-runtime/internal/repositories"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
	xerror "github.com/A2MaTex/a2matex-runtime/pkg/x-error"
)

func TestAutomationIntegratedAcceptance(t *testing.T) {
	t.Run("A_combined_execution", func(t *testing.T) {
		for _, tc := range []struct {
			name                                            string
			devices                                         int
			absent, appearing, retry, failedRead, failedTap bool
		}{
			{name: "three_cycles", devices: 1}, {name: "independent_devices", devices: 2},
			{name: "absent", devices: 1, absent: true}, {name: "appearing", devices: 1, appearing: true},
			{name: "retry", devices: 1, retry: true}, {name: "failed_read", devices: 1, failedRead: true}, {name: "failed_tap", devices: 1, failedTap: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				w := t23Workload(t, false, true)
				if tc.retry {
					w = t23Edit(t, w, func(g map[string]any) {
						t23Node(t, g, t23Tap)["retryPolicy"] = map[string]any{"maxAttempts": 2, "delayMs": 100}
					})
				}
				if tc.appearing {
					w = t23Edit(t, w, func(g map[string]any) {
						t23Node(t, g, t23Check)["bindings"].(map[string]any)["waitMs"] = map[string]any{"kind": "LITERAL", "value": 6000}
					})
				}
				var faults, probes atomic.Uint64
				w.configure = func(d *t11Device) {
					d.finishAfter = t23Cycles
					if tc.retry || tc.failedTap {
						d.tapFault = func(context.Context, string) error {
							if faults.Add(1) == 1 || tc.failedTap {
								code := constants.CommandFailed
								if tc.retry {
									code = constants.CommandStartFailed
								}
								return xerror.CommandError{Code: code, Message: "controlled Tap failure", Retryable: tc.retry}
							}
							return nil
						}
					}
					if tc.absent || tc.appearing || tc.failedRead {
						d.query = func(_ context.Context, _ string, _ string, n uint64) (adb.ElementQueryResult, error) {
							if tc.absent || (tc.appearing && probes.Add(1) == 1) {
								return adb.ElementQueryResult{}, nil
							}
							if tc.failedRead && n == 2 {
								return adb.ElementQueryResult{VisibleMatches: 2}, nil
							}
							text := "value"
							if n >= t23Cycles {
								text = "done"
							}
							return adb.ElementQueryResult{VisibleMatches: 1, Text: text}, nil
						}
					}
				}
				f := newT11Fixture(t, tc.devices, "android.tap", 0, nil, nil, w)
				defer f.close(t)
				wantStatus := constants.ExecutionSucceeded
				if tc.failedRead || tc.failedTap {
					wantStatus = constants.ExecutionFailed
				}
				snapshot := t23Settled(t, f, wantStatus)
				if f.snapshot.RunGroup.Summary.Queued != tc.devices {
					t.Fatal("CREATED snapshot was not frozen")
				}
				for _, member := range snapshot.DeviceExecutions {
					if member.Status != wantStatus {
						t.Fatal(member)
					}
					visits := t23Visits
					messages := t23Messages
					if tc.absent {
						visits, messages = 6, 5
					}
					if tc.retry {
						visits++
					}
					if tc.failedRead {
						visits, messages = 11, 8
					}
					if tc.failedTap {
						visits, messages = 2, 2
					}
					if got := t23Count(t, f, "SELECT count(*) FROM node_attempts WHERE device_execution_id=?", member.ID); got != visits {
						t.Fatalf("visits=%d want=%d", got, visits)
					}
					if got := t23Count(t, f, "SELECT count(*) FROM execution_events WHERE device_execution_id=? AND event_type='PUBLISHER_MESSAGE'", member.ID); got != messages {
						t.Fatalf("messages=%d want=%d", got, messages)
					}
					// New visits retain attemptNumber=1; only the explicit retry has number 2.
					retried := t23Count(t, f, "SELECT count(*) FROM node_attempts WHERE device_execution_id=? AND attempt_number>1", member.ID)
					if (retried == 1) != tc.retry {
						t.Fatal("retry identity", retried)
					}
					if !tc.failedRead && !tc.failedTap && !tc.absent {
						var output string
						t11Require(t, f.store.DB().QueryRowContext(t.Context(), "SELECT output_json FROM node_attempts WHERE device_execution_id=? AND node_id=? ORDER BY sequence DESC LIMIT 1", member.ID, t23Read).Scan(&output))
						if output != `{"text":"done"}` {
							t.Fatal("latest Read output was not used", output)
						}
					}
				}
				if tc.retry && t23Count(t, f, "SELECT count(*) FROM execution_events WHERE run_group_id=? AND event_type='PUBLISHER_MESSAGE' AND json_extract(payload_json,'$.outcome')='FAILURE'", snapshot.RunGroup.ID) != 0 {
					t.Fatal("interim retry emitted failure")
				}
				if tc.absent && f.device.queries.Load() != 1 {
					t.Fatal("absent branch invoked Read")
				}
				if tc.appearing && f.device.queries.Load() != 7 {
					t.Fatal("polling created incorrect query count", f.device.queries.Load())
				}
				expectedDispatches := uint64(t23Cycles * tc.devices)
				if tc.retry {
					expectedDispatches++
				}
				if !tc.absent && !tc.failedTap && !tc.failedRead && f.device.dispatches.Load() != expectedDispatches {
					t.Fatal("incorrect dispatch count", f.device.dispatches.Load())
				}
				f.close(t) // Join publication before comparing the fixture counters.
				f.metrics.mu.Lock()
				countedMessages := f.metrics.messages
				f.metrics.mu.Unlock()
				if uint64(t23Count(t, f, "SELECT count(*) FROM execution_events WHERE run_group_id=? AND event_type='PUBLISHER_MESSAGE'", snapshot.RunGroup.ID)) != countedMessages {
					t.Fatal("message counter omitted a final outcome")
				}
			})
		}
	})
	t.Run("B_observation_and_controls", func(t *testing.T) {
		f := newT11Fixture(t, 1, "android.tap", 0, nil, nil, t23Workload(t, false, true))
		defer f.close(t)
		final := t23Settled(t, f, constants.ExecutionSucceeded)
		trace := t23Replay(t, f, f.snapshot.Cursor, final.Cursor)
		var messages []execution.Event
		for i, event := range trace {
			if event.Type != constants.EventPublisherMessage {
				continue
			}
			if event.NodeID != "" || event.NodeAttemptID != "" || event.DeviceExecutionID == "" || i == 0 || trace[i-1].Type != constants.EventAttemptStateChanged {
				t.Fatal("message correlation/order", event)
			}
			var payload map[string]any
			t11Require(t, json.Unmarshal(event.Payload, &payload))
			if len(payload) != 2 || payload["outcome"] != "SUCCESS" {
				t.Fatal(payload)
			}
			messages = append(messages, event)
		}
		if len(messages) != t23Messages || string(messages[0].Payload) != `{"outcome":"SUCCESS","message":"Workflow started"}` {
			t.Fatal("startup/repeated messages", len(messages))
		}
		middle := messages[len(messages)/2].Cursor
		head := t23Replay(t, f, f.snapshot.Cursor, middle)
		tail := t23Replay(t, f, middle, final.Cursor)
		if len(head)+len(tail) != len(trace) {
			t.Fatal("reconnect lost or duplicated frames")
		}
		for i, event := range append(head, tail...) {
			if event.Cursor != trace[i].Cursor {
				t.Fatal("reconnect order")
			}
		}
		var replay execution.Snapshot
		t11Require(t, f.http(t.Context(), http.MethodPost, "/runs", f.request, &replay, http.StatusOK, "replay"))
		if replay.RunGroup.ID != final.RunGroup.ID || f.device.dispatches.Load() != t23Cycles {
			t.Fatal("POST replay dispatched again")
		}

		w := t23Edit(t, t23Workload(t, true, true), func(g map[string]any) { t23Node(t, g, t23Tap)["postDelayMs"] = 5000 })
		active := newT11Fixture(t, 1, "android.tap", 0, nil, nil, w)
		defer active.close(t)
		// Committed Tap message is the barrier proving its post-delay is pending.
		ctx, cancel := context.WithTimeout(t.Context(), t11RequestTimeout)
		defer cancel()
		ticker := time.NewTicker(time.Millisecond)
		defer ticker.Stop()
		for t23Count(t, active, "SELECT count(*) FROM execution_events WHERE run_group_id=? AND event_type='PUBLISHER_MESSAGE' AND json_extract(payload_json,'$.message')='Tap dispatched'", active.snapshot.RunGroup.ID) == 0 {
			select {
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			case <-ticker.C:
			}
		}
		t11Require(t, active.action(ctx, "PAUSE", constants.ExecutionPaused))
		before := active.device.dispatches.Load()
		t11Require(t, active.action(ctx, "RESUME", constants.ExecutionRunning))
		t11Require(t, active.action(ctx, "CANCEL", constants.ExecutionCancelled))
		if active.device.dispatches.Load() != before || before != 1 {
			t.Fatal("completed Tap was repeated")
		}
		if t23Count(t, active, "SELECT count(*) FROM execution_events WHERE run_group_id=? AND event_type='PUBLISHER_MESSAGE' AND json_extract(payload_json,'$.outcome')='FAILURE'", active.snapshot.RunGroup.ID) != 0 {
			t.Fatal("Cancel fabricated failure text")
		}
	})
	t.Run("C_bounded_persistence", func(t *testing.T) {
		w := t23Edit(t, t23Workload(t, true, true), func(g map[string]any) { t23Node(t, g, t23Tap)["postDelayMs"] = 5000 })
		f := newT11Fixture(t, 1, "android.tap", 0, nil, nil, w)
		defer f.close(t)
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
		defer cancel()
		ticker := time.NewTicker(20 * time.Millisecond)
		defer ticker.Stop()
		t11Require(t, f.action(ctx, "PAUSE", constants.ExecutionPaused))
		// Seed bounded technical history through the existing journal fixture
		// seam. Throughput belongs to opt-in measurements, not this race test.
		seed := make([]execution.PendingEvent, constants.EventRetention+constants.EventPruneBatchSize)
		for i := range seed {
			seed[i] = execution.PendingEvent{Type: constants.EventRunGroupStateChanged,
				RunGroupID: f.snapshot.RunGroup.ID, OccurredAt: time.Now(), Payload: json.RawMessage(`{"status":"PAUSED"}`)}
		}
		t11Require(t, f.repo.WithWriteTx(ctx, func(tx repositories.Tx) error {
			_, err := execution.AppendEventBatches(ctx, tx, seed)
			return err
		}))
		for {
			var floor int64
			t11Require(t, f.store.DB().QueryRowContext(ctx, "SELECT replay_floor FROM event_stream_state WHERE id=1").Scan(&floor))
			if floor > 1 {
				break
			}
			select {
			case <-ctx.Done():
				t.Fatal("retention floor not exercised", ctx.Err())
			case <-ticker.C:
			}
		}
		t11Require(t, f.replayCheck(ctx))
		for {
			sample, err := f.sample(ctx, true)
			t11Require(t, err)
			if sample.Events <= constants.EventRetention && sample.EligibleAttempts == 0 {
				break
			}
			select {
			case <-ctx.Done():
				t.Fatal("paused cleanup did not drain", sample)
			case <-ticker.C:
			}
		}
		if t23Count(t, f, "SELECT count(*) FROM execution_events WHERE event_type='PUBLISHER_MESSAGE' AND (node_attempt_id IS NOT NULL OR node_id IS NOT NULL)") != 0 {
			t.Fatal("publisher event retained private correlation")
		}
		rows, err := f.store.DB().QueryContext(ctx, "PRAGMA foreign_key_check")
		t11Require(t, err)
		invalid := rows.Next()
		t11Require(t, rows.Err())
		t11Require(t, rows.Close())
		if invalid {
			t.Fatal("foreign key violation")
		}
		t11Require(t, f.action(ctx, "CANCEL", constants.ExecutionCancelled))
		f.close(t)
		// Full physical-capacity/pinned-download coverage is reused from the
		// existing opt-in W5 matrix and focused ArtifactService regressions.

	})
	t.Run("D_harness_and_handoff", func(t *testing.T) {
		data, err := os.ReadFile("../validation/testdata/automation-acceptance-parity.json")
		t11Require(t, err)
		var parity struct {
			Cases []struct{ Source, SourceSHA256, RuntimeIRCanonicalSHA256 string }
		}
		t11Require(t, json.Unmarshal(data, &parity))
		if len(parity.Cases) != 2 {
			t.Fatal("both Backend compiler cases are required")
		}
		for _, c := range parity.Cases {
			workload := t23Workload(t, c.Source == "compile-forever-loop.json", true)
			// Git may use CRLF on Windows; whitespace does not change compiler semantics.
			sourceDigest := sha256.Sum256([]byte(strings.ReplaceAll(string(workload.source), "\r\n", "\n")))
			f := newT11Fixture(t, 1, "android.tap", 0, nil, nil, workload)
			func() {
				defer f.close(t)
				if hex.EncodeToString(sourceDigest[:]) != c.SourceSHA256 {
					t.Fatal("parity source changed; regenerate both compiler expectations")
				}
				var document map[string]any
				t11Require(t, json.Unmarshal(f.request.RuntimeIR, &document))
				if c.Source == "compile-integrated-loop.json" || c.Source == "compile-forever-loop.json" {
					if document["minimumRuntimeVersion"] != constants.RuntimeIRVariableOperationsMinimumVersion {
						t.Fatal("updated Set Variable definition floor missing")
					}
					// This archived T23 digest predates the Set Variable definition upgrade.
					// Verify its original content separately from today's explicit floor check.
					document["minimumRuntimeVersion"] = "0.3.0"
				}
				canonical, err := json.Marshal(document)
				t11Require(t, err)
				digest := sha256.Sum256(canonical)
				if hex.EncodeToString(digest[:]) != c.RuntimeIRCanonicalSHA256 {
					t.Fatal("Backend/Runtime complete IR mismatch", c.Source, string(canonical))
				}
			}()
		}
		for _, tc := range []struct {
			mode, profile string
			valid         bool
		}{
			{"", "", true}, {"short", "core", true}, {"short", "integrated", true}, {"soak", "integrated", true},
			{"", "integrated", false}, {"android", "integrated", false}, {"short", "unknown", false},
		} {
			_, err := t11Configuration(func(key string) string {
				if key == "A2MATEX_T11_MODE" {
					return tc.mode
				}
				if key == "A2MATEX_T11_PROFILE" {
					return tc.profile
				}
				return ""
			})
			if (err == nil) != tc.valid {
				t.Fatal(tc, err)
			}
		}
		cursor, err := t11ReadEvents(t.Context(), io.NopCloser(strings.NewReader("id: 8\n")), false, "7")
		if cursor != "7" || !errors.Is(err, io.EOF) {
			t.Fatal("unprocessed frame advanced cursor", cursor, err)
		}
		report, err := newT11Recorder("acceptance", t.TempDir())
		t11Require(t, err)
		report.report.Profile = "integrated"
		report.check("retained failure", false, "controlled evidence")
		report.report.Checks = append(report.report.Checks, t11Check{"Native Windows", "Pending", "not executed"}, t11Check{"8–12 hours", "Pending", "not executed"})
		t11Require(t, report.close())
		data, err = os.ReadFile(filepath.Join(report.dir, "results.json"))
		t11Require(t, err)
		var saved t11Report
		t11Require(t, json.Unmarshal(data, &saved))
		if saved.Profile != "integrated" || len(saved.Checks) != 3 || saved.Checks[0].Status != "Fail" || saved.Checks[2].Status != "Pending" {
			t.Fatal("evidence was lost", saved)
		}
		f := newT11Fixture(t, 1, "android.tap", 0, nil, nil, t23Workload(t, false, false))
		defer f.close(t)
		final := t23Settled(t, f, constants.ExecutionSucceeded)
		if t23Count(t, f, "SELECT count(*) FROM execution_events WHERE run_group_id=? AND event_type='PUBLISHER_MESSAGE'", final.RunGroup.ID) != 0 {
			t.Fatal("disabled messages emitted")
		}
		if t23Count(t, f, "SELECT count(*) FROM node_attempts WHERE device_execution_id=?", final.DeviceExecutions[0].ID) != t23Visits {
			t.Fatal("disabled messages changed execution")
		}
	})
}
