package attempts

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/A2MaTex/a2matex-runtime/internal/execution"
	"github.com/A2MaTex/a2matex-runtime/internal/execution/bindings"
	"github.com/A2MaTex/a2matex-runtime/internal/execution/invocation"
	"github.com/A2MaTex/a2matex-runtime/internal/execution/outcomes"
	"github.com/A2MaTex/a2matex-runtime/internal/execution/variableoperation"
	"github.com/A2MaTex/a2matex-runtime/internal/execution/variables"
	"github.com/A2MaTex/a2matex-runtime/internal/handlers/registry"
	"github.com/A2MaTex/a2matex-runtime/internal/validation"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
	xerror "github.com/A2MaTex/a2matex-runtime/pkg/x-error"
)

// variable captures, invokes and confirms once under the run's variable gate.
func (c *Coordinator) variable(ctx context.Context, request Request, started time.Time, sequence int64) (Result, error) {
	active := Result{Began: true, Sequence: sequence}
	if request.Node.TimeoutMS < 1 || request.Node.TimeoutMS > validation.NodeTimeoutMaxMS {
		return active, attemptError("invocation_timeout_invalid", xerror.ErrInvocationInvalid)
	}
	work, cancel := context.WithTimeout(ctx, time.Duration(request.Node.TimeoutMS)*time.Millisecond)
	defer cancel()
	model, _, stageError := variableoperation.DecodeConfig(work, request.Node.Config)
	if stageError == nil && model == nil {
		stageError = xerror.CommandError{Code: constants.CommandInputUnsupported, Message: "Set Variable configuration is invalid"}
	}
	inputs, resolveError := c.dependencies.Bindings.ResolveNonVariableInputs(work, request.Node, request.Values)
	if stageError == nil {
		stageError = resolveError
	}
	var observation invocation.Observation
	var finish execution.FinishAttemptRequest
	var outcome outcomes.Result
	var committed execution.CheckpointResult
	var err, authorityError error
	checkpointStarted := false
	if stageError == nil {
		write := execution.VariableWrite{AttemptRef: request.Ref, Name: model.Name, Scope: model.Scope}
		committed, err = request.VariableStore.Update(work, write, func(work context.Context, lookup variables.Lookup) (json.RawMessage, error) {
			values := request.Values
			values.Variables = bindings.VariableView{RunGroupID: request.Ref.RunGroupID,
				DeviceExecutionID: request.Ref.DeviceExecutionID, Lookup: bindings.VariableLookup(lookup)}
			for _, input := range model.Inputs() {
				if _, captured := inputs[input.Key]; captured {
					continue
				}
				value, err := c.dependencies.Bindings.Resolve(work, request.Node, input.Key, values)
				if err != nil {
					return nil, err
				}
				inputs[input.Key] = value
			}
			if err := entryError(ctx, request); err != nil {
				if snapshot(request).GroupCancellation {
					observation.ParentError = context.Canceled
					return nil, xerror.ErrVariableNotPrepared
				}
				return nil, err
			}
			if request.BeforeInvoke != nil {
				if err := request.BeforeInvoke(work, request.Node.TimeoutMS); err != nil {
					if snapshot(request).GroupCancellation {
						observation.ParentError = context.Canceled
						return nil, xerror.ErrVariableNotPrepared
					}
					authorityError = err
					return nil, err
				}
			}
			var err error
			observation, err = c.dependencies.Invoker.InvokeAttempt(ctx, work, request.Node, registry.Invocation{
				ADBSerial: request.ADBSerial, Config: request.Node.Config, Inputs: inputs,
			})
			if err != nil {
				return nil, err
			}
			if observation.HandlerError != nil || observation.AttemptError != nil || observation.ParentError != nil {
				return nil, xerror.ErrVariableNotPrepared
			}
			return observation.Variable, nil
		}, func(context.Context) (execution.CheckpointResult, bool, error) {
			refreshVariableContexts(ctx, work, &observation)
			var err error
			finish, outcome, err = c.completion(ctx, request, observation, nil, started)
			if outcome.Status == constants.ExecutionSucceeded && contextError(work) != nil {
				refreshVariableContexts(ctx, work, &observation)
				finish, outcome, err = c.completion(ctx, request, observation, nil, started)
			}
			if err != nil {
				return execution.CheckpointResult{}, false, err
			}
			if outcome.Status != constants.ExecutionSucceeded {
				return execution.CheckpointResult{}, false, xerror.ErrVariableNotPrepared
			}
			checkpointStarted = true
			result, err := c.dependencies.Checkpoints.FinishAttempt(ctx, finish)
			if err == nil && result.Disposition == constants.CheckpointCommitted {
				err = confirmed(result, sequence, "attempt_finish_unconfirmed")
			}
			return result, true, err
		})
	}
	if err != nil || stageError != nil {
		if checkpointStarted {
			return active, xerror.WithOperation("run_node_attempt", err)
		}
		if errors.Is(err, xerror.ErrVariableInvalid) || errors.Is(err, xerror.ErrVariableUnavailable) {
			return active, xerror.WithOperation("run_node_attempt", err)
		}
		refreshVariableContexts(ctx, work, &observation)
		if authorityError != nil && observation.AttemptError == nil && observation.ParentError == nil && !snapshot(request).GroupCancellation {
			return active, xerror.WithOperation("run_node_attempt", authorityError)
		}
		if stageError == nil && !errors.Is(err, xerror.ErrVariableNotPrepared) {
			stageError = err
		}
		finish, outcome, err = c.completion(ctx, request, observation, stageError, started)
		if err != nil {
			return active, err
		}
		committed, err = c.dependencies.Checkpoints.FinishAttempt(ctx, finish)
		if err != nil {
			return active, xerror.WithOperation("run_node_attempt", err)
		}
	}
	if err := confirmed(committed, sequence, "attempt_finish_unconfirmed"); err != nil {
		return active, err
	}
	return Result{Began: true, Finished: true, Sequence: committed.Sequence, Cursor: committed.Cursor,
		Outcome: outcome, NextNodeID: finish.NextNodeID, Retry: finish.Retry}, nil
}

func refreshVariableContexts(ctx, work context.Context, observation *invocation.Observation) {
	if err := contextError(work); err != nil {
		observation.AttemptError = err
	}
	if err := contextError(ctx); err != nil {
		observation.ParentError = err
	}
}
