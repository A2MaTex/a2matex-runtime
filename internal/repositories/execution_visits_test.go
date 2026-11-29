package repositories

import (
	"encoding/json"
	"errors"
	"math"
	"sync"
	"testing"
	"time"

	"github.com/A2MaTex/a2matex-runtime/internal/execution"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
	xerror "github.com/A2MaTex/a2matex-runtime/pkg/x-error"
	"github.com/google/uuid"
)

func TestCheckpointRepeatedVisitFencesOldRequests(t *testing.T) {
	repo, cp, admission := checkpointFixture(t, 1)
	first := beginFixture(admission, 0, 50)
	requireBegin(t, cp, first, 1, "4")
	finish := finishFixture(first)
	finish.NextNodeID = "switch"
	requireFinish(t, cp, finish, 1, "6")
	bridge := first
	bridge.NodeID, bridge.AttemptID = "switch", uuid.NewString()
	bridge.ExpectedDeviceStatus, bridge.ExpectedSequence = constants.ExecutionRunning, 1
	bridge.Now = finish.Now
	requireBegin(t, cp, bridge, 2, "7")
	bridgeFinish := finishFixture(bridge)
	bridgeFinish.NextNodeID = first.NodeID
	requireFinish(t, cp, bridgeFinish, 2, "9")

	// These requests match the current node/status, but precede the return edge.
	stale := first
	stale.ExpectedDeviceStatus, stale.Now = constants.ExecutionRunning, bridgeFinish.Now
	for _, id := range []string{first.AttemptID, uuid.NewString()} {
		stale.AttemptID = id
		if result, err := cp.BeginAttempt(t.Context(), stale); err != nil || result.Disposition != constants.CheckpointStale {
			t.Fatalf("stale request dispatched: %+v %v", result, err)
		}
	}
	revisit := stale
	revisit.AttemptID, revisit.ExpectedSequence = uuid.NewString(), 2
	requireBegin(t, cp, revisit, 3, "10")
	if result, err := cp.FinishAttempt(t.Context(), finish); err != nil || result.Disposition != constants.CheckpointAlreadyFinalized {
		t.Fatalf("old finish: %+v %v", result, err)
	}
	before, err := repo.SnapshotByID(t.Context(), admission.RunGroupID)
	if err != nil {
		t.Fatal(err)
	}
	// Simulate later retention only inside this isolated fixture.
	if _, err := repo.PruneEvents(t.Context(), 0, constants.EventPruneBatchSize); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.store.DB().ExecContext(t.Context(), "DELETE FROM node_attempts WHERE id=?", first.AttemptID); err != nil {
		t.Fatal(err)
	}
	if result, err := cp.FinishAttempt(t.Context(), finish); err != nil || result.Disposition != constants.CheckpointStale {
		t.Fatalf("pruned finish: %+v %v", result, err)
	}
	unchanged, err := repo.SnapshotByID(t.Context(), admission.RunGroupID)
	if err != nil || unchanged.Cursor != before.Cursor || *unchanged.DeviceExecutions[0].NextNodeID != *before.DeviceExecutions[0].NextNodeID {
		t.Fatal("old finish changed current visit", unchanged, err)
	}
	// Finish the current visit through Switch and return again; no active-attempt
	// guard can now mask the stale-sequence check for the pruned first UUID.
	next := finishFixture(revisit)
	next.NextNodeID = "switch"
	if _, err := cp.FinishAttempt(t.Context(), next); err != nil {
		t.Fatal(err)
	}
	bridge.AttemptID, bridge.ExpectedSequence, bridge.Now = uuid.NewString(), 3, next.Now
	if result, err := cp.BeginAttempt(t.Context(), bridge); err != nil || result.Disposition != constants.CheckpointCommitted {
		t.Fatal(result, err)
	}
	bridgeFinish = finishFixture(bridge)
	bridgeFinish.NextNodeID = first.NodeID
	if _, err := cp.FinishAttempt(t.Context(), bridgeFinish); err != nil {
		t.Fatal(err)
	}
	beforeStale, err := repo.SnapshotByID(t.Context(), admission.RunGroupID)
	if err != nil {
		t.Fatal(err)
	}
	stale.AttemptID, stale.Now = first.AttemptID, bridgeFinish.Now
	if result, err := cp.BeginAttempt(t.Context(), stale); err != nil || result.Disposition != constants.CheckpointStale {
		t.Fatalf("pruned old begin dispatched: %+v %v", result, err)
	}
	after, err := repo.SnapshotByID(t.Context(), admission.RunGroupID)
	if err != nil || after.Cursor != beforeStale.Cursor || *after.DeviceExecutions[0].NextNodeID != first.NodeID {
		t.Fatal(after, err)
	}
}

func TestCheckpointSequenceValidationAndExhaustion(t *testing.T) {
	repo, cp, admission := checkpointFixture(t, 1)
	begin := beginFixture(admission, 0, 50)
	foreign := begin
	foreign.RunGroupID = uuid.NewString()
	if result, err := cp.BeginAttempt(t.Context(), foreign); err != nil || result.Disposition != constants.CheckpointStale {
		t.Fatal("foreign group used a device checkpoint", result, err)
	}
	begin.ExpectedSequence = -1
	if _, err := cp.BeginAttempt(t.Context(), begin); !errors.Is(err, xerror.ErrExecutionInvalidInput) {
		t.Fatal("negative sequence accepted", err)
	}
	begin.ExpectedSequence = 1
	if result, err := cp.BeginAttempt(t.Context(), begin); err != nil || result.Disposition != constants.CheckpointStale {
		t.Fatal("wrong sequence accepted", result, err)
	}
	begin.ExpectedSequence = 0
	requireBegin(t, cp, begin, 1, "4")
	finish := finishFixture(begin)
	finish.NextNodeID = "next"
	requireFinish(t, cp, finish, 1, "6")
	begin.NodeID, begin.AttemptID = "next", uuid.NewString()
	begin.ExpectedDeviceStatus, begin.ExpectedSequence = constants.ExecutionRunning, 1
	begin.Now = finish.Now.Add(-time.Millisecond)
	if _, err := cp.BeginAttempt(t.Context(), begin); !errors.Is(err, xerror.ErrExecutionInvalidInput) {
		t.Fatal("time regression accepted", err)
	}
	if _, err := repo.store.DB().ExecContext(t.Context(), "UPDATE node_attempts SET sequence=?", int64(math.MaxInt64)); err != nil {
		t.Fatal(err)
	}
	begin.Now, begin.ExpectedSequence = finish.Now, math.MaxInt64
	if _, err := cp.BeginAttempt(t.Context(), begin); !errors.Is(err, xerror.ErrExecutionPersistence) {
		t.Fatal("sequence wrapped", err)
	}
}

func TestCheckpointConcurrentFreshIdentitiesAndRetryNumbering(t *testing.T) {
	_, cp, admission := checkpointFixture(t, 1)
	first := beginFixture(admission, 0, 50)
	first.MaxAttempts = 3
	type outcome struct {
		request execution.BeginAttemptRequest
		result  execution.CheckpointResult
		err     error
	}
	results := make(chan outcome, 2)
	var wg sync.WaitGroup
	for range 2 {
		request := first
		request.AttemptID = uuid.NewString()
		wg.Go(func() {
			result, err := cp.BeginAttempt(t.Context(), request)
			results <- outcome{request, result, err}
		})
	}
	wg.Wait()
	close(results)
	committed, stale := 0, 0
	for got := range results {
		if got.err != nil {
			t.Fatal(got.err)
		}
		switch got.result.Disposition {
		case constants.CheckpointCommitted:
			committed++
			first = got.request
		case constants.CheckpointStale:
			stale++
		}
	}
	if committed != 1 || stale != 1 {
		t.Fatal("concurrent begins", committed, stale)
	}
	for number := 1; number <= 3; number++ {
		finish := finishFixture(first)
		finish.Status, finish.Output, finish.Error = constants.ExecutionFailed, nil, json.RawMessage(retryableCheckpointError)
		if number < 3 {
			finish.NextNodeID, finish.Retry = first.NodeID, &execution.RetryDecision{MaxAttempts: 3}
		}
		if _, err := cp.FinishAttempt(t.Context(), finish); err != nil {
			t.Fatal(err)
		}
		if number == 3 {
			break
		}
		retry := first
		retry.AttemptID, retry.ExpectedDeviceStatus, retry.ExpectedSequence = uuid.NewString(), constants.ExecutionRunning, int64(number)
		retry.Now = finish.Now
		if result, err := cp.BeginAttempt(t.Context(), retry); err != nil || result.Disposition != constants.CheckpointStale {
			t.Fatal("reset retry number bypassed predecessor", result, err)
		}
		retry.AttemptNumber, retry.PreviousAttemptID = number+1, uuid.NewString()
		if result, err := cp.BeginAttempt(t.Context(), retry); err != nil || result.Disposition != constants.CheckpointStale {
			t.Fatal("foreign predecessor accepted", result, err)
		}
		retry.PreviousAttemptID = first.AttemptID
		missing := retry
		missing.ExpectedSequence = 0
		if _, err := cp.BeginAttempt(t.Context(), missing); !errors.Is(err, xerror.ErrExecutionInvalidInput) {
			t.Fatal("retry without sequence accepted", err)
		}
		if result, err := cp.BeginAttempt(t.Context(), retry); err != nil || result.Disposition != constants.CheckpointCommitted || result.Sequence != int64(number+1) {
			t.Fatal(result, err)
		}
		first = retry
	}
}
