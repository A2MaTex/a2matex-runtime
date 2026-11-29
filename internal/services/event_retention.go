package services

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/A2MaTex/a2matex-runtime/internal/execution"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
	xerror "github.com/A2MaTex/a2matex-runtime/pkg/x-error"
)

// EventRetention performs bounded maintenance outside execution checkpoints.
type EventRetention struct {
	repository execution.EventRetentionRepository
	artifacts  execution.ArtifactMaintainer
	logger     *slog.Logger
	cancel     context.CancelFunc
	done       chan struct{}
	failure    error
}

func NewEventRetention(repository execution.EventRetentionRepository, artifacts execution.ArtifactMaintainer, logger *slog.Logger) *EventRetention {
	return &EventRetention{
		repository: repository,
		artifacts:  artifacts,
		logger:     logger, done: make(chan struct{}),
	}
}

func (s *EventRetention) Start(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	runCtx, cancel := context.WithCancel(ctx)
	s.cancel = cancel
	go s.run(runCtx)
	return nil
}

func (s *EventRetention) run(ctx context.Context) {
	defer close(s.done)
	s.failure = s.maintain(ctx)
}

func (s *EventRetention) maintain(ctx context.Context) error {
	var position execution.AttemptSweepPosition
	var dirty, eventsDone, artifactsDone, artifactsMore bool
	sweeping := true
	var failures, removedEvents int
	var delay time.Duration
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		if err := s.wait(ctx, timer, delay, &dirty); err != nil {
			return nil
		}
		if !sweeping && dirty {
			position, sweeping, dirty = execution.AttemptSweepPosition{}, true, false
		}
		started := time.Now()
		var err error
		if !eventsDone {
			removedEvents, err = s.repository.PruneEvents(ctx, constants.EventRetention, constants.EventPruneBatchSize)
			eventsDone = err == nil
		}
		// Pruning later event batches can release attempts behind the sweep
		// cursor, even when no new execution has committed in the meantime.
		if err == nil && removedEvents != 0 {
			dirty = true
		}
		if !sweeping && dirty {
			position, sweeping, dirty = execution.AttemptSweepPosition{}, true, false
		}
		var attempts execution.AttemptPruneResult
		if err == nil && !artifactsDone && s.artifacts != nil {
			artifactsMore, err = s.artifacts.MaintainArtifacts(ctx)
			artifactsDone = err == nil
		}
		if err == nil && sweeping {
			attempts, err = s.repository.PruneAttempts(ctx, position)
		}
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			failures++
			s.logPruneFailure(ctx, err, failures, time.Since(started))
			if !errors.Is(err, xerror.ErrExecutionBusy) || errors.Is(err, xerror.ErrExecutionCommitUnknown) || failures >= constants.MaintenanceFailureLimit {
				return xerror.WithOperation("maintain_execution_history", err)
			}
			delay = constants.MaintenanceRetryInterval
			continue
		}
		failures, eventsDone, artifactsDone = 0, false, false
		if sweeping {
			position, sweeping = attempts.Next, !attempts.End
		}
		if removedEvents != 0 || attempts.Examined != 0 {
			s.logger.DebugContext(ctx, "execution history maintenance completed", "component", "event_retention",
				"event", "history_maintenance_completed", "operation", "maintain_execution_history",
				"events_removed", removedEvents, "attempts_examined", attempts.Examined,
				"attempts_removed", attempts.Removed, "duration_ms", time.Since(started).Milliseconds())
		}
		if !sweeping && dirty {
			position, sweeping, dirty = execution.AttemptSweepPosition{}, true, false
		}
		if removedEvents == constants.EventPruneBatchSize || sweeping || artifactsMore {
			delay = constants.MaintenanceCatchUpInterval
			continue
		}
		select {
		case <-ctx.Done():
			return nil
		case <-s.repository.EventMaintenance():
			dirty = true
		}
		// Keep a fixed deadline so continuous signals cannot starve maintenance.
		delay = max(0, time.Until(started.Add(constants.MaintenanceInterval)))
	}
}

// wait remembers coalesced signals without extending the timer deadline.
func (s *EventRetention) wait(ctx context.Context, timer *time.Timer, delay time.Duration, dirty *bool) error {
	if delay <= 0 {
		select {
		case <-s.repository.EventMaintenance():
			*dirty = true
		default:
		}
		return ctx.Err()
	}
	timer.Reset(delay)
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-s.repository.EventMaintenance():
			*dirty = true
		case <-timer.C:
			return nil
		}
	}
}

func (s *EventRetention) logPruneFailure(ctx context.Context, err error, failures int, duration time.Duration) {
	failure := xerror.WithOperation("maintain_execution_history", err)
	var operation *xerror.OperationError
	errors.As(failure, &operation)
	attrs := []slog.Attr{
		slog.String("component", "event_retention"),
		slog.String("event", "history_maintenance_failed"),
		slog.String("operation", operation.Operation),
		slog.Int("consecutive_failures", failures),
		slog.Int64("duration_ms", duration.Milliseconds()),
	}
	if operation.Detail != "" {
		attrs = append(attrs, slog.String("reason", operation.Detail))
	}
	if code := xerror.ExecutionFailureCode(err); code != "" {
		attrs = append(attrs, slog.String("error_code", code))
	}
	s.logger.LogAttrs(ctx, slog.LevelError, "execution history maintenance failed", attrs...)
}

func (s *EventRetention) Wait() error {
	<-s.done
	return s.failure
}

func (s *EventRetention) Shutdown(ctx context.Context) error {
	if s.cancel == nil {
		return nil
	}
	s.cancel()
	select {
	case <-s.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
