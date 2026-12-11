// Package finditem searches one Android list without retaining probe history.
package finditem

import (
	"context"
	"errors"
	"time"

	"github.com/A2MaTex/a2matex-runtime/internal/execution/elementquery"
	"github.com/A2MaTex/a2matex-runtime/internal/handlers/registry"
	"github.com/A2MaTex/a2matex-runtime/internal/platform/adb"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
	xerror "github.com/A2MaTex/a2matex-runtime/pkg/x-error"
)

type Device interface {
	CaptureHierarchy(context.Context, string) (adb.HierarchyCapture, error)
	Dispatch(context.Context, string, adb.DeviceCommand) error
}

type FindItem struct{ device Device }

func NewFindItem(device Device) *FindItem { return &FindItem{device: device} }

// Invoke owns one bounded search. Internal gestures are never retried independently.
func (h *FindItem) Invoke(ctx context.Context, call registry.Invocation) (map[string]any, error) {
	enteredAt := time.Now()
	if err := attemptError(ctx); err != nil {
		return nil, err
	}
	attemptDeadline, ok := ctx.Deadline()
	if !ok || !adb.ValidSerial(call.ADBSerial) {
		return nil, failure("check_dispatch_context", "invalid_find_context", constants.InternalError, "invalid device search request")
	}
	config, issues, err := elementquery.DecodeConfig(ctx, call.Config)
	if err != nil {
		return nil, xerror.WithOperation("validate_find_config", err)
	}
	if len(issues) > 0 {
		return nil, failure("validate_find_config", "config_invalid", constants.CommandInputUnsupported, "Find Item config does not match its contract")
	}
	matcher, err := elementquery.NewMatcher(ctx, config.Match, call.Inputs)
	if err != nil {
		return nil, err
	}
	// Cap before conversion: publisher milliseconds may exceed time.Duration's range.
	searchDeadline := enteredAt.Add(boundedWait(config.Search.SearchTimeoutMS, attemptDeadline.Sub(enteredAt)))
	completedScrolls := int64(0)
	geometryRecaptures := 0
	confirmedAbsent := false
	for {
		if err := attemptError(ctx); err != nil {
			return nil, err
		}
		if !time.Now().Before(searchDeadline) {
			return searchEnded(confirmedAbsent)
		}
		deadline := minDeadline(searchDeadline, time.Now().Add(constants.AndroidElementCaptureTimeout))
		probe, cancel := context.WithDeadline(ctx, deadline)
		capture, captureErr := h.device.CaptureHierarchy(probe, call.ADBSerial)
		var result elementquery.Result
		if captureErr == nil {
			result, captureErr = matcher.Match(probe, capture.Snapshot, capture.Display)
		}
		probeErr := probe.Err()
		completedAt := time.Now()
		cancel()
		// Do not carry a snapshot into the following gesture/wait/next capture.
		capture = adb.HierarchyCapture{}
		if err := operationError(ctx, captureErr, probeErr, deadline, completedAt, !searchDeadline.After(deadline), "capture_timed_out"); err != nil {
			var operation *xerror.OperationError
			if errors.As(err, &operation) && (operation.Detail == constants.ElementContainerBoundsInvalid || operation.Detail == constants.ElementTargetBoundsInvalid) {
				if !completedAt.Before(searchDeadline) {
					return nil, timedOut("search_operation_timed_out")
				}
				if geometryRecaptures < constants.FindItemGeometryRecaptures {
					geometryRecaptures++
					confirmedAbsent = false
					continue // Fresh observation of the same view; no gesture or independent attempt.
				}
			}
			return nil, err
		}
		if result.Target != nil {
			if err := attemptError(ctx); err != nil {
				return nil, err
			}
			if !time.Now().Before(searchDeadline) {
				return nil, timedOut("search_operation_timed_out")
			}
			t := result.Target
			return map[string]any{"x": t.X, "y": t.Y, "left": t.Bounds.Min.X, "top": t.Bounds.Min.Y,
				"right": t.Bounds.Max.X, "bottom": t.Bounds.Max.Y, "text": t.Text, "contentDescription": t.ContentDescription}, nil
		}
		confirmedAbsent = true
		if completedScrolls == config.Search.MaxScrolls {
			return nil, notFound("scroll_budget_exhausted")
		}
		if err := attemptError(ctx); err != nil {
			return nil, err
		}
		if !time.Now().Before(searchDeadline) {
			return searchEnded(true)
		}
		command, err := scrollCommand(result.Container, config.Search)
		if err != nil {
			return nil, err
		}
		if err := attemptError(ctx); err != nil {
			return nil, err
		}
		if !time.Now().Before(searchDeadline) {
			return searchEnded(true)
		}
		gesture, cancel := context.WithDeadline(ctx, searchDeadline)
		err = h.device.Dispatch(gesture, call.ADBSerial, command)
		gestureErr, completedAt := gesture.Err(), time.Now()
		cancel()
		if err := operationError(ctx, err, gestureErr, searchDeadline, completedAt, true, "search_operation_timed_out"); err != nil {
			return nil, err
		}
		completedScrolls++
		gap := boundedWait(config.Search.SettleMS, time.Until(searchDeadline))
		if gap > 0 {
			timer := time.NewTimer(gap)
			select {
			case <-ctx.Done():
			case <-timer.C:
			}
			timer.Stop()
		}
	}
}

func boundedWait(milliseconds int64, remaining time.Duration) time.Duration {
	if remaining <= 0 {
		return 0
	}
	if milliseconds > int64(remaining/time.Millisecond) {
		return remaining
	}
	return time.Duration(milliseconds) * time.Millisecond
}
func minDeadline(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}
func attemptError(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return xerror.WithOperation("check_find_attempt", err)
	}
	if deadline, ok := ctx.Deadline(); ok && !time.Now().Before(deadline) {
		return xerror.WithOperation("check_find_attempt", context.DeadlineExceeded)
	}
	return nil
}

// Parent/control fences win; genuine failures remain failures rather than absence.
func operationError(ctx context.Context, err, childErr error, deadline, completed time.Time, searchLimit bool, reason string) error {
	if parent := attemptError(ctx); parent != nil {
		return parent
	}
	deadlineResult := err == nil || errors.Is(err, context.DeadlineExceeded) ||
		(errors.Is(err, context.Canceled) && errors.Is(childErr, context.DeadlineExceeded))
	if deadlineResult && !completed.Before(deadline) {
		if searchLimit {
			reason = "search_operation_timed_out"
		}
		return timedOut(reason)
	}
	if err == nil {
		return nil
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return timedOut("search_operation_timed_out")
	}
	var command xerror.CommandError
	var pointer *xerror.CommandError
	classified := errors.As(err, &command)
	if !classified && errors.As(err, &pointer) && pointer != nil {
		command, classified = *pointer, true
	}
	if classified {
		command.Retryable = false
		// Keep only classified context; never copy a raw adapter cause into public errors.
		var operation *xerror.OperationError
		if errors.As(err, &operation) {
			return &xerror.OperationError{Operation: operation.Operation, Detail: operation.Detail, Err: command}
		}
		return xerror.WithOperation("find_item", command)
	}
	return xerror.WithOperation("find_item", err)
}
func searchEnded(confirmedAbsent bool) (map[string]any, error) {
	if confirmedAbsent {
		return nil, notFound("search_budget_exhausted")
	}
	return nil, timedOut("search_observation_timed_out")
}
func notFound(reason string) error {
	return failure("find_item", reason, constants.ElementNotFound, "No matching Android element was found within the configured search budget.")
}
func timedOut(reason string) error {
	return failure("find_item", reason, constants.CommandTimedOut, "The Android list search took too long. Increase the search time or verify device responsiveness.")
}
func failure(operation, reason, code, message string) error {
	return &xerror.OperationError{Operation: operation, Detail: reason, Err: xerror.CommandError{Code: code, Message: message}}
}
