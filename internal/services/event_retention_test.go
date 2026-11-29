package services

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/A2MaTex/a2matex-runtime/internal/execution"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
	xerror "github.com/A2MaTex/a2matex-runtime/pkg/x-error"
)

type retentionStub struct {
	signal   chan struct{}
	calls    chan struct{}
	prune    func(context.Context, int, int) (int, error)
	attempts func(context.Context, execution.AttemptSweepPosition) (execution.AttemptPruneResult, error)
}

func (s *retentionStub) PruneEvents(ctx context.Context, retain, batch int) (int, error) {
	removed, err := s.prune(ctx, retain, batch)
	select {
	case s.calls <- struct{}{}:
	case <-ctx.Done():
	}
	return removed, err
}

func (s *retentionStub) EventMaintenance() <-chan struct{} { return s.signal }

func (s *retentionStub) PruneAttempts(ctx context.Context, after execution.AttemptSweepPosition) (execution.AttemptPruneResult, error) {
	if s.attempts != nil {
		return s.attempts(ctx, after)
	}
	return execution.AttemptPruneResult{End: true}, nil
}

func awaitPrune(t *testing.T, calls <-chan struct{}) {
	t.Helper()
	select {
	case <-calls:
	case <-time.After(3 * time.Second):
		t.Fatal("retention did not run")
	}
}

func TestEventRetentionStartupBatchesAndCommitSignal(t *testing.T) {
	count := 0
	pages := 0
	repo := &retentionStub{signal: make(chan struct{}, 1), calls: make(chan struct{}, 8)}
	repo.attempts = func(context.Context, execution.AttemptSweepPosition) (execution.AttemptPruneResult, error) {
		pages++
		return execution.AttemptPruneResult{End: true}, nil
	}
	repo.prune = func(_ context.Context, retain, batch int) (int, error) {
		if retain != constants.EventRetention || batch != constants.EventPruneBatchSize {
			return 0, errors.New("unexpected retention limits")
		}
		count++
		if count <= 2 {
			return batch, nil
		}
		return 0, nil
	}
	service := NewEventRetention(repo, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err := service.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = service.Shutdown(context.Background()) })
	for range 3 {
		awaitPrune(t, repo.calls)
	}
	repo.signal <- struct{}{}
	awaitPrune(t, repo.calls)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := service.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	if err := service.Wait(); err != nil {
		t.Fatal(err)
	}
	if pages < 3 {
		t.Fatal("later event pruning did not restart a completed attempt sweep", pages)
	}
}

func TestEventRetentionSuccessfulPassResetsRetryBudget(t *testing.T) {
	repo := &retentionStub{signal: make(chan struct{}, 1), calls: make(chan struct{}, 16)}
	calls := 0
	repo.prune = func(context.Context, int, int) (int, error) {
		calls++
		if calls == 1 || calls == 2 || calls == 4 || calls == 5 {
			return 0, xerror.ErrExecutionBusy
		}
		return 0, nil
	}
	completed := make(chan struct{})
	passes := 0
	repo.attempts = func(context.Context, execution.AttemptSweepPosition) (execution.AttemptPruneResult, error) {
		passes++
		if passes == 1 {
			repo.signal <- struct{}{}
		} else if passes == 2 {
			close(completed)
		}
		return execution.AttemptPruneResult{End: true}, nil
	}
	s := NewEventRetention(repo, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err := s.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Shutdown(context.Background()) })
	select {
	case <-completed:
	case <-s.done:
		t.Fatal("successful pass did not reset consecutive failures", s.Wait())
	case <-time.After(7 * time.Second):
		t.Fatal("retry/wake path failed to make progress")
	}
	if err := s.Shutdown(t.Context()); err != nil || s.Wait() != nil {
		t.Fatal(err)
	}
	if calls != 6 {
		t.Fatal("unexpected retry count", calls)
	}
}

func TestEventRetentionFatalFailureReachesWait(t *testing.T) {
	repo := &retentionStub{signal: make(chan struct{}, 1), calls: make(chan struct{}, 8),
		prune: func(context.Context, int, int) (int, error) { return 0, errors.New("storage failed") }}
	service := NewEventRetention(repo, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err := service.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = service.Shutdown(context.Background()) })
	awaitPrune(t, repo.calls)
	finished := make(chan error, 1)
	go func() { finished <- service.Wait() }()
	select {
	case err := <-finished:
		if err == nil {
			t.Fatal("maintenance failure was hidden")
		}
	case <-time.After(time.Second):
		t.Fatal("fatal failure did not terminate owned worker")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := service.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestEventRetentionRetriesAndResumesFailedPage(t *testing.T) {
	repo := &retentionStub{signal: make(chan struct{}, 1), calls: make(chan struct{}, 16),
		prune: func(context.Context, int, int) (int, error) { return 0, nil }}
	var attemptCalls int
	finished := make(chan struct{})
	repo.attempts = func(_ context.Context, after execution.AttemptSweepPosition) (execution.AttemptPruneResult, error) {
		attemptCalls++
		if after != (execution.AttemptSweepPosition{}) {
			t.Error("failed page advanced its position", after)
		}
		if attemptCalls <= 2 {
			return execution.AttemptPruneResult{}, xerror.ErrExecutionBusy
		}
		close(finished)
		return execution.AttemptPruneResult{End: true}, nil
	}
	s := NewEventRetention(repo, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err := s.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Shutdown(context.Background()) })
	select {
	case <-finished:
	case <-time.After(4 * time.Second):
		t.Fatal("transient page never recovered")
	}
	if err := s.Shutdown(t.Context()); err != nil || s.Wait() != nil {
		t.Fatal(err)
	}
	if attemptCalls != 3 || len(repo.calls) != 1 {
		t.Fatalf("retried a successful event batch: attempts=%d events=%d", attemptCalls, len(repo.calls))
	}
}

func TestEventRetentionRetryExhaustionAndUnknownCommit(t *testing.T) {
	for _, tc := range []struct {
		name    string
		failure error
		calls   int
	}{
		{"busy", xerror.ErrExecutionBusy, constants.MaintenanceFailureLimit},
		{"unknown commit is never retried", errors.Join(xerror.ErrExecutionBusy, xerror.ErrExecutionCommitUnknown), 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := &retentionStub{signal: make(chan struct{}, 1), calls: make(chan struct{}, 8),
				prune: func(context.Context, int, int) (int, error) { return 0, tc.failure }}
			s := NewEventRetention(repo, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
			if err := s.Start(t.Context()); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = s.Shutdown(context.Background()) })
			done := make(chan error, 1)
			go func() { done <- s.Wait() }()
			select {
			case err := <-done:
				if !errors.Is(err, tc.failure) {
					t.Fatal(err)
				}
			case <-time.After(4 * time.Second):
				t.Fatal("failure was not escalated")
			}
			if len(repo.calls) != tc.calls {
				t.Fatal("unexpected retry count", len(repo.calls))
			}
		})
	}
}

func TestEventRetentionSignalDuringFinalPageAndIdleCancellation(t *testing.T) {
	repo := &retentionStub{signal: make(chan struct{}, 1), calls: make(chan struct{}, 16), prune: func(context.Context, int, int) (int, error) { return 0, nil }}
	var pages int
	reswept := make(chan struct{})
	repo.attempts = func(_ context.Context, after execution.AttemptSweepPosition) (execution.AttemptPruneResult, error) {
		pages++
		if pages == 1 {
			repo.signal <- struct{}{}
		} // A commit/protection release during the final query.
		if pages == 2 {
			close(reswept)
		}
		return execution.AttemptPruneResult{End: true}, nil
	}
	s := NewEventRetention(repo, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err := s.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Shutdown(context.Background()) })
	select {
	case <-reswept:
	case <-time.After(3 * time.Second):
		t.Fatal("lost final-page signal")
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if err := s.Shutdown(ctx); err != nil || s.Wait() != nil {
		t.Fatal(err)
	}
}

type retentionArtifacts struct{ calls int }

func (a *retentionArtifacts) MaintainArtifacts(context.Context) (bool, error) {
	a.calls++
	return false, xerror.ErrExecutionBusy
}

func TestArtifactMaintenanceFailureBudgetSurvivesSuccessfulEventPhase(t *testing.T) {
	repo := &retentionStub{signal: make(chan struct{}, 1), calls: make(chan struct{}, 16), prune: func(context.Context, int, int) (int, error) { return 0, nil }}
	artifacts := &retentionArtifacts{}
	s := NewEventRetention(repo, artifacts, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err := s.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Shutdown(context.Background()) })
	done := make(chan error, 1)
	go func() { done <- s.Wait() }()
	select {
	case err := <-done:
		if !errors.Is(err, xerror.ErrExecutionBusy) {
			t.Fatal(err)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("artifact failures were hidden by event success")
	}
	if artifacts.calls != constants.MaintenanceFailureLimit || len(repo.calls) != 1 {
		t.Fatal("acknowledged work repeated or failure budget reset", artifacts.calls, len(repo.calls))
	}
}
