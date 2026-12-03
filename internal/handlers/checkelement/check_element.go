// Package checkelement checks visible Android elements within one attempt.
package checkelement

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"regexp"
	"time"

	"github.com/A2MaTex/a2matex-runtime/internal/handlers/registry"
	"github.com/A2MaTex/a2matex-runtime/internal/platform/adb"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
	xerror "github.com/A2MaTex/a2matex-runtime/pkg/x-error"
)

type Querier interface {
	QueryElement(context.Context, string, string) (adb.ElementQueryResult, error)
}

type CheckElement struct{ querier Querier }

func NewCheckElement(querier Querier) *CheckElement { return &CheckElement{querier: querier} }

var selectorID = regexp.MustCompile(constants.AndroidSelectorIDPattern)

func (h *CheckElement) Invoke(ctx context.Context, call registry.Invocation) (map[string]any, error) {
	enteredAt := time.Now()
	if err := attemptError(ctx); err != nil {
		return nil, err
	}
	attemptDeadline, ok := ctx.Deadline()
	if !ok || !adb.ValidSerial(call.ADBSerial) {
		return nil, xerror.WithOperation("check_dispatch_context", xerror.CommandError{Code: constants.InternalError, Message: "invalid device query request"})
	}
	selector, wait, err := parseInputs(call)
	if err != nil {
		return nil, err
	}
	var searchDeadline time.Time
	if wait > 0 {
		searchDeadline = enteredAt.Add(wait)
	}
	confirmedAbsent := false
	for {
		if err := attemptError(ctx); err != nil {
			return nil, err
		}
		now := time.Now()
		if wait > 0 && !now.Before(searchDeadline) {
			return searchExpired(confirmedAbsent)
		}
		deadline := now.Add(constants.AndroidElementCaptureTimeout)
		searchLimit := wait > 0 && !searchDeadline.After(deadline)
		if searchLimit {
			deadline = searchDeadline
		}
		if !attemptDeadline.After(deadline) {
			deadline = attemptDeadline
		}
		probeCtx, cancel := context.WithDeadline(ctx, deadline)
		result, queryErr := h.querier.QueryElement(probeCtx, call.ADBSerial, selector)
		completedAt, probeErr := time.Now(), probeCtx.Err()
		cancel()
		if err := attemptError(ctx); err != nil {
			return nil, err
		}
		// Only our deadline can turn a cancelled/late probe into a search result.
		deadlineResult := queryErr == nil || errors.Is(queryErr, context.DeadlineExceeded) ||
			(errors.Is(queryErr, context.Canceled) && errors.Is(probeErr, context.DeadlineExceeded))
		if deadlineResult && !completedAt.Before(deadline) {
			if searchLimit {
				return searchExpired(confirmedAbsent)
			}
			return nil, timeoutError("capture_timed_out", "The Android UI check took too long. Verify device responsiveness and try again.")
		}
		if queryErr != nil {
			return nil, xerror.WithOperation("check_element", queryErr)
		}
		if result.VisibleMatches > 0 {
			return presence(true), nil
		}
		if wait == 0 {
			return presence(false), nil
		}
		confirmedAbsent = true
		gap := min(constants.AndroidElementProbeInterval, time.Until(searchDeadline), time.Until(attemptDeadline))
		if gap <= 0 {
			continue
		}
		timer := time.NewTimer(gap)
		select {
		case <-ctx.Done():
		case <-timer.C:
		}
		timer.Stop()
	}
}

func parseInputs(call registry.Invocation) (string, time.Duration, error) {
	invalid := func(reason, message string) (string, time.Duration, error) {
		return "", 0, &xerror.OperationError{Operation: "validate_inputs", Detail: reason,
			Err: xerror.CommandError{Code: constants.CommandInputUnsupported, Message: message}}
	}
	if len(call.Config) != 0 {
		return invalid("unexpected_config_fields", "Check Element requires empty config")
	}
	for name := range call.Inputs {
		if name != "selector_id" && name != "waitMs" {
			return invalid("unexpected_input_fields", "Check Element accepts only selector_id and optional waitMs")
		}
	}
	var selector *string
	if json.Unmarshal(call.Inputs["selector_id"], &selector) != nil || selector == nil || !selectorID.MatchString(*selector) {
		return invalid("invalid_selector_id", "Provide a full Android resource ID for Check Element")
	}
	raw, present := call.Inputs["waitMs"]
	if !present {
		return *selector, 0, nil
	}
	var wait *float64
	if json.Unmarshal(raw, &wait) != nil || wait == nil || *wait < 0 || *wait > constants.MaxAndroidElementWaitMS || math.Trunc(*wait) != *wait {
		return invalid("invalid_wait_duration", "Check Element requires waitMs to be an integer from 0 to 300000")
	}
	return *selector, time.Duration(*wait) * time.Millisecond, nil
}

func attemptError(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return xerror.WithOperation("check_attempt", err)
	}
	if deadline, ok := ctx.Deadline(); ok && !time.Now().Before(deadline) {
		return xerror.WithOperation("check_attempt", context.DeadlineExceeded)
	}
	return nil
}
func presence(exists bool) map[string]any { return map[string]any{"exists": exists} }
func searchExpired(confirmedAbsent bool) (map[string]any, error) {
	if confirmedAbsent {
		return presence(false), nil
	}
	return nil, timeoutError("search_observation_timed_out", "The search ended before an Android UI check completed. Increase the wait duration or verify device responsiveness.")
}
func timeoutError(reason, message string) error {
	return &xerror.OperationError{Operation: "check_element", Detail: reason,
		Err: xerror.CommandError{Code: constants.CommandTimedOut, Message: message}}
}
