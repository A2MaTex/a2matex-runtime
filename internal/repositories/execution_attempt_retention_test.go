package repositories

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/A2MaTex/a2matex-runtime/internal/execution"
	"github.com/A2MaTex/a2matex-runtime/internal/services"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
	xerror "github.com/A2MaTex/a2matex-runtime/pkg/x-error"
)

func seedRetentionAttempts(t *testing.T, repo *ExecutionRepository, deviceID string, count int) {
	t.Helper()
	// Use one fixture statement, including every finalized status and a running
	// row that is deliberately not latest to test both protections independently.
	const insert = `WITH RECURSIVE visits(n) AS (SELECT 1 UNION ALL SELECT n+1 FROM visits WHERE n < ?)
INSERT INTO node_attempts(id,device_execution_id,sequence,node_id,attempt_number,status,started_at,finished_at,output_json,error_json)
SELECT printf('00000000-0000-4000-8000-%012d',1000+n),?,n,'tap',1,
CASE n WHEN 2 THEN 'FAILED' WHEN 3 THEN 'TIMED_OUT' WHEN 4 THEN 'CANCELLED' WHEN 5 THEN 'INTERRUPTED' WHEN 6 THEN 'RUNNING' WHEN 7 THEN 'FAILED' ELSE 'SUCCEEDED' END,
1,CASE n WHEN 6 THEN NULL ELSE 2 END,
CASE WHEN n NOT IN (2,3,4,5,6,7) THEN '{}' ELSE NULL END,
CASE WHEN n IN (2,3,5,7) THEN '{"code":"CONTROLLED_FAILURE"}' ELSE NULL END FROM visits`
	if _, err := repo.store.DB().ExecContext(t.Context(), insert, count, deviceID); err != nil {
		t.Fatal(err)
	}
}

func sweepAttempts(t *testing.T, repo *ExecutionRepository) int {
	t.Helper()
	var after execution.AttemptSweepPosition
	removed := 0
	for {
		page, err := repo.PruneAttempts(t.Context(), after)
		if err != nil {
			t.Fatal(err)
		}
		if page.Examined > constants.AttemptPruneBatchSize || page.Removed > page.Examined {
			t.Fatal("unbounded page", page)
		}
		removed += page.Removed
		if page.End {
			return removed
		}
		if page.Next == after {
			t.Fatal("protected page did not advance")
		}
		after = page.Next
	}
}

func TestAttemptRetentionEligibilityPagingAndHistory(t *testing.T) {
	repo, _, admission := checkpointFixture(t, 1)
	device := admission.Devices[0].DeviceExecutionID
	const count = constants.AttemptPruneBatchSize*2 + 17
	seedRetentionAttempts(t, repo, device, count)
	err := repo.WithWriteTx(t.Context(), func(tx Tx) error {
		_, err := tx.AppendEvents(t.Context(), []execution.PendingEvent{{Type: constants.EventAttemptStateChanged, OccurredAt: admission.Now, RunGroupID: admission.RunGroupID, DeviceExecutionID: device, NodeAttemptID: testExecutionID(1001), NodeID: "tap", Payload: []byte(`{"status":"SUCCEEDED","attemptNumber":1,"output":{}}`)}})
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(t.Context(), `INSERT INTO artifacts VALUES (?,?,'owned.png','image/png',1,1,1,'digest',1)`, testExecutionID(900), testExecutionID(1002))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	before, err := repo.EventWatermark(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if removed := sweepAttempts(t, repo); removed != count-4 {
		t.Fatal("wrong protected set", removed)
	}
	for _, tc := range []struct {
		name      string
		after     int64
		limit     int
		want      []int64
		truncated bool
		next      int64
	}{
		{"contiguous first page", 0, 2, []int64{1, 2}, false, 2},
		{"gap after requested sequence", 2, 100, []int64{6, count}, true, 0},
		{"first partial page gap", 3, 1, []int64{6}, true, 6},
		{"beyond latest", 9223372036854775807, 100, nil, false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			page, err := repo.Attempts(t.Context(), device, tc.after, tc.limit)
			if err != nil || page.FirstRetainedSequence == nil || *page.FirstRetainedSequence != 1 || page.HistoryTruncated != tc.truncated || len(page.Attempts) != len(tc.want) {
				t.Fatalf("page=%+v err=%v", page, err)
			}
			for i, want := range tc.want {
				if page.Attempts[i].Sequence != want {
					t.Fatal(page)
				}
			}
			if tc.next == 0 && page.NextAfterSequence != nil || tc.next != 0 && (page.NextAfterSequence == nil || *page.NextAfterSequence != tc.next) {
				t.Fatal("bad continuation", page)
			}
		})
	}
	if after, err := repo.EventWatermark(t.Context()); err != nil || after != before {
		t.Fatal("attempt cleanup changed event floor/watermark", after, err)
	}
	if _, err := repo.PruneEvents(t.Context(), 0, constants.EventPruneBatchSize); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.store.DB().ExecContext(t.Context(), "DELETE FROM artifacts"); err != nil {
		t.Fatal(err)
	}
	if removed := sweepAttempts(t, repo); removed != 2 {
		t.Fatal("released references remained pinned", removed)
	}
	page, err := repo.Attempts(t.Context(), device, 0, 0)
	if err != nil || !page.HistoryTruncated || page.FirstRetainedSequence == nil || *page.FirstRetainedSequence != 6 || len(page.Attempts) != 2 {
		t.Fatal(page, err)
	}
	if _, err := repo.LookupRequest(t.Context(), admission.RequestID); err != nil {
		t.Fatal("retention deleted idempotency", err)
	}
	var violations int
	if err := repo.store.DB().QueryRowContext(t.Context(), "SELECT count(*) FROM pragma_foreign_key_check").Scan(&violations); err != nil || violations != 0 {
		t.Fatal(violations, err)
	}
}

func TestAttemptRetentionWorkerSettlesStartupAndProtectionRelease(t *testing.T) {
	repo, _, admission := checkpointFixture(t, 1)
	device := admission.Devices[0].DeviceExecutionID
	seedRetentionAttempts(t, repo, device, constants.AttemptPruneBatchSize*2+1)
	worker := services.NewEventRetention(repo, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err := worker.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = worker.Shutdown(context.Background()) })
	awaitCount := func(want int) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
		defer cancel()
		for {
			var count int
			if err := repo.store.DB().QueryRowContext(ctx, "SELECT count(*) FROM node_attempts").Scan(&count); err != nil {
				t.Fatal(err)
			}
			if count == want {
				return
			}
			select {
			case <-ctx.Done():
				t.Fatalf("retained=%d want=%d", count, want)
			case <-time.After(5 * time.Millisecond):
			}
		}
	}
	awaitCount(2) // RUNNING and latest.
	if _, err := repo.store.DB().ExecContext(t.Context(), "UPDATE node_attempts SET status='CANCELLED',finished_at=2 WHERE sequence=6"); err != nil {
		t.Fatal(err)
	}
	wake := repo.EventWakeup()
	repo.NotifyMaintenance()
	awaitCount(1)
	select {
	case <-wake:
		t.Fatal("protection release woke SSE without an event")
	default:
	}
	if err := worker.Shutdown(t.Context()); err != nil || worker.Wait() != nil {
		t.Fatal(err)
	}
}

func TestAttemptRetentionQueryPlansAndBusyClassification(t *testing.T) {
	repo, _, admission := checkpointFixture(t, 1)
	for _, query := range []string{
		`SELECT id FROM node_attempts WHERE (device_execution_id,sequence)>('x',1) ORDER BY device_execution_id,sequence LIMIT 128`,
		`SELECT 1 FROM execution_events WHERE node_attempt_id='x'`,
		`SELECT 1 FROM artifacts WHERE attempt_id='x'`,
		`SELECT 1 FROM node_attempts WHERE device_execution_id='x' AND sequence>1 LIMIT 1`,
	} {
		rows, err := repo.store.DB().QueryContext(t.Context(), "EXPLAIN QUERY PLAN "+query)
		if err != nil {
			t.Fatal(err)
		}
		var indexed bool
		for rows.Next() {
			var a, b, c int
			var detail string
			if err := rows.Scan(&a, &b, &c, &detail); err != nil {
				t.Fatal(err)
			}
			indexed = indexed || strings.Contains(detail, "INDEX")
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil || !indexed {
			t.Fatal("unindexed retention lookup", query, err)
		}
	}
	other, err := sql.Open("sqlite", filepath.Join(repo.store.StateDirectory(), "execution.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if _, err := other.ExecContext(t.Context(), "BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	defer other.ExecContext(context.Background(), "ROLLBACK")
	if _, err := repo.store.DB().ExecContext(t.Context(), "PRAGMA busy_timeout=0"); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.PruneEvents(t.Context(), 0, constants.EventPruneBatchSize); !errors.Is(err, xerror.ErrExecutionBusy) || !errors.Is(err, xerror.ErrExecutionPersistence) || errors.Is(err, xerror.ErrExecutionCommitUnknown) {
		t.Fatal("precommit lock not safely classified", err)
	}
	if _, err := other.ExecContext(t.Context(), "ROLLBACK"); err != nil {
		t.Fatal(err)
	}
	if result, err := repo.PruneAttempts(t.Context(), execution.AttemptSweepPosition{}); err != nil || !result.End {
		t.Fatal(result, err)
	}
	if page, err := repo.Attempts(t.Context(), admission.Devices[0].DeviceExecutionID, 0, 0); err != nil || page.FirstRetainedSequence != nil || page.HistoryTruncated {
		t.Fatal(page, err)
	}
	for _, after := range []execution.AttemptSweepPosition{{Sequence: 1}, {DeviceExecutionID: "invalid", Sequence: 1}, {DeviceExecutionID: admission.Devices[0].DeviceExecutionID, Sequence: -1}} {
		if _, err := repo.PruneAttempts(t.Context(), after); !errors.Is(err, xerror.ErrExecutionInvalidInput) {
			t.Fatal(fmt.Sprint(after), err)
		}
	}
}
