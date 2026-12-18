package attempts

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/A2MaTex/a2matex-runtime/internal/execution"
	"github.com/A2MaTex/a2matex-runtime/internal/execution/invocation"
	"github.com/A2MaTex/a2matex-runtime/internal/execution/outcomes"
	"github.com/A2MaTex/a2matex-runtime/internal/execution/retry"
	"github.com/A2MaTex/a2matex-runtime/internal/execution/routing"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
	xerror "github.com/A2MaTex/a2matex-runtime/pkg/x-error"
)

func (c *Coordinator) completion(ctx context.Context, request Request, observation invocation.Observation,
	stageError error, started time.Time,
) (execution.FinishAttemptRequest, outcomes.Result, error) {
	var checked json.RawMessage
	if stageError == nil && observation.HandlerError == nil && observation.AttemptError == nil && observation.ParentError == nil {
		checked, stageError = c.dependencies.Outputs.ValidateNode(ctx, request.Node, observation.Output)
		if stageError == nil && request.Node.Type == constants.SaveReportNodeType && observation.Report == nil {
			stageError = xerror.WithOperation("stage_report_values", xerror.CommandError{
				Code: constants.InternalError, Message: "Save Report staging contract is invalid",
			})
		}
	}
	persisted := checked
	if request.Node.Type == constants.CallAPINodeType {
		persisted, stageError = prepareHTTP(ctx, &observation, checked, stageError, request.Node.Config)
	}
	now := c.dependencies.Now().UTC()
	if now.Before(started) {
		now = started
	}
	control := snapshot(request)
	outcome := normalize(ctx, observation, checked, stageError, control, request.Node.Type)
	if outcome.Status == constants.ExecutionSucceeded && !successFits(request, now, persisted) {
		checked = nil
		stageError = xerror.CommandError{Code: constants.NodeOutputInvalid, Message: "Node output exceeds the execution event limit"}
		outcome = normalize(ctx, observation, nil, stageError, control, request.Node.Type)
	}
	var next string
	var decision *execution.RetryDecision
	var err error
	if !outcome.Stop {
		decision, err = retry.Decide(ctx, request.Node.RetryPolicy, request.AttemptNumber, outcome)
		if err == nil && decision != nil {
			next = request.Node.ID
		}
		if err == nil && decision == nil {
			var route routing.Decision
			var routeError error
			if request.Node.Type == constants.SwitchNodeType {
				route, routeError = c.dependencies.Routes.SelectSwitch(ctx, request.Node.ID, outcome.Status, observation.SelectedPort)
			} else {
				route, routeError = c.dependencies.Routes.Select(ctx, request.Node.ID, outcome.Status)
			}
			next, err = route.NextNodeID, routeError
		}
		if err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
			// A new guard failure must not be combined with an old handler failure.
			observation, checked, stageError = invocation.Observation{HTTPSummary: observation.HTTPSummary}, nil, err
		}
	}
	// Freeze only after sampling the latest authority and parent stop signal.
	control = snapshot(request)
	outcome = normalize(ctx, observation, checked, stageError, control, request.Node.Type)
	if outcome.Stop {
		next, decision = "", nil
	}
	if outcome.Error != nil && outcome.Error.Code == constants.PersistenceFailed {
		return execution.FinishAttemptRequest{}, outcomes.Result{}, attemptError("attempt_finish_unconfirmed", xerror.ErrExecutionPersistence)
	}
	if outcome.Status == constants.ExecutionCancelled && !control.GroupCancellation {
		return execution.FinishAttemptRequest{}, outcomes.Result{}, attemptError("attempt_cancellation_unsettled", context.Canceled)
	}
	finish := execution.FinishAttemptRequest{AttemptRef: request.Ref, NodeType: request.Node.Type,
		Status: outcome.Status, Output: outcome.Output, NextNodeID: next, Retry: decision,
		GroupCancellation: control.GroupCancellation, Now: now, ShutdownDeadline: control.ShutdownDeadline}
	if request.Node.Type == constants.SaveReportNodeType && outcome.Status == constants.ExecutionSucceeded &&
		decision == nil && !control.GroupCancellation {
		finish.Report = observation.Report
	}
	if request.Node.Type == constants.CallAPINodeType {
		if outcome.Status == constants.ExecutionSucceeded {
			finish.Output = persisted
		} else {
			finish.HTTPSummary = observation.HTTPSummary
		}
	}
	if outcome.Error != nil {
		finish.Error, err = json.Marshal(outcome.Error)
		if err != nil {
			return execution.FinishAttemptRequest{}, outcomes.Result{}, attemptError("attempt_finish_unconfirmed", xerror.ErrAttemptInvalid)
		}
	}
	finish.PublisherMessage = selectPublisherMessage(ctx, request, observation, control, outcome, decision)
	return finish, outcome, nil
}

func selectPublisherMessage(ctx context.Context, request Request, observation invocation.Observation,
	control Control, outcome outcomes.Result, retry *execution.RetryDecision,
) *execution.PublisherMessage {
	policy := request.Node.Messages
	if policy == nil || retry != nil || control.GroupCancellation || ctx.Err() != nil || observation.ParentError != nil {
		return nil
	}
	if outcome.Error != nil && (outcome.Error.Code == constants.InternalError || outcome.Error.Code == constants.PersistenceFailed) {
		return nil
	}
	var message execution.PublisherMessage
	switch outcome.Status {
	case constants.ExecutionSucceeded:
		message.Outcome, message.Message = constants.PublisherOutcomeSuccess, policy.Success
	case constants.ExecutionFailed, constants.ExecutionTimedOut:
		// A parent deadline is a lifecycle stop; device failures can also set Stop.
		if outcome.Status == constants.ExecutionTimedOut && outcome.Stop {
			return nil
		}
		message.Outcome, message.Message = constants.PublisherOutcomeFailure, policy.Failure
	default:
		return nil
	}
	if message.Message == "" {
		return nil
	}
	return &message
}

func normalize(ctx context.Context, observation invocation.Observation, checked json.RawMessage, stageError error, control Control, nodeType string) outcomes.Result {
	outcome := outcomes.Normalize(ctx, observation, checked, stageError)
	if nodeType == constants.CallAPINodeType && outcome.Error != nil {
		message := execution.CallAPIErrorMessage(outcome.Error.Code)
		if message == "" {
			outcome = outcomes.Result{Status: constants.ExecutionFailed, Stop: true,
				Error: &xerror.CommandError{Code: constants.InternalError, Message: constants.OutcomeInternalErrorMessage}}
		} else {
			outcome.Error.Message, outcome.Error.Retryable = message, false
		}
	}
	infrastructure := outcome.Error != nil && (outcome.Error.Code == constants.InternalError || outcome.Error.Code == constants.PersistenceFailed)
	if control.GroupCancellation && !infrastructure {
		return outcomes.Result{Status: constants.ExecutionCancelled, Stop: true}
	}
	return outcome
}

// successFits mirrors D4's success payload without publishing a probe event.
func successFits(request Request, now time.Time, output json.RawMessage) bool {
	payload, err := json.Marshal(struct {
		Status        string          `json:"status"`
		AttemptNumber int             `json:"attemptNumber"`
		Output        json.RawMessage `json:"output"`
	}{constants.ExecutionSucceeded, request.AttemptNumber, output})
	return err == nil && execution.ValidEvent(execution.PendingEvent{Type: constants.EventAttemptStateChanged,
		OccurredAt: now, RunGroupID: request.Ref.RunGroupID, DeviceExecutionID: request.Ref.DeviceExecutionID,
		NodeAttemptID: request.Ref.AttemptID, NodeID: request.Ref.NodeID, Payload: payload})
}
