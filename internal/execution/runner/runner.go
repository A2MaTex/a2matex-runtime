// Package runner executes an admitted workflow sequentially for one device.
package runner

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/A2MaTex/a2matex-runtime/internal/execution"
	"github.com/A2MaTex/a2matex-runtime/internal/execution/attempts"
	"github.com/A2MaTex/a2matex-runtime/internal/execution/bindings"
	"github.com/A2MaTex/a2matex-runtime/internal/execution/invocation"
	"github.com/A2MaTex/a2matex-runtime/internal/execution/ir"
	"github.com/A2MaTex/a2matex-runtime/internal/execution/outputs"
	"github.com/A2MaTex/a2matex-runtime/internal/execution/retry"
	"github.com/A2MaTex/a2matex-runtime/internal/execution/routing"
	"github.com/A2MaTex/a2matex-runtime/internal/execution/variables"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
	xerror "github.com/A2MaTex/a2matex-runtime/pkg/x-error"
	"github.com/google/uuid"
)

type Dependencies struct {
	Bindings    *bindings.Resolver
	Invoker     *invocation.Invoker
	Outputs     *outputs.Validator
	Checkpoints attempts.Checkpoints
	Artifacts   attempts.ScreenshotArtifacts
	HTTP        attempts.HTTPTransport
	Uploader    execution.ArtifactUploader
	Now         func() time.Time
}

type Request struct {
	State        *Continuation
	Permission   func(context.Context, int64, execution.Boundary) (bool, error)
	BeforeBegin  func(context.Context, int64) (bool, error)
	BeforeInvoke func(context.Context, int64) error
	Park         <-chan struct{}
	PauseWake    func() <-chan struct{}

	RunGroupID        string
	DeviceExecutionID string
	ADBSerial         string
	WorkflowInputs    ir.Object
	Variables         bindings.VariableView
	VariableStore     *variables.Store
	Control           func() attempts.Control
	BeforeAttempt     func(context.Context, execution.Boundary) (bool, error)
}

// AttemptEvidence records acknowledgements, not a claim about current SQLite state.
type AttemptEvidence struct {
	Ref      execution.AttemptRef
	Began    bool
	Finished bool
	Sequence int64
	Cursor   string
}

// Result has a DeviceStatus only for a confirmed terminal device checkpoint.
// On an error, LastAttempt and NextNodeID are evidence for lifecycle settlement.
type Result struct {
	Parked        bool
	DeviceStatus  string
	TerminalError *xerror.CommandError
	NextNodeID    string
	LastAttempt   AttemptEvidence
}

type attemptRunner interface {
	Run(context.Context, attempts.Request) (attempts.Result, error)
}

type Runner struct {
	entryNodeID string
	nodes       map[string]ir.Node
	attempts    attemptRunner
}

// New borrows a G1-checked document immutably for this runner's lifetime.
func New(ctx context.Context, document *ir.Document, dependencies Dependencies) (*Runner, error) {
	const operation = "configure_device_runner"
	if err := ctx.Err(); err != nil {
		return nil, xerror.WithOperation(operation, err)
	}
	if document == nil || len(document.Nodes) == 0 || len(document.Nodes) > constants.RuntimeIRMaxNodes {
		return nil, runnerError(operation, "runner_document_invalid")
	}
	nodes := make(map[string]ir.Node, len(document.Nodes))
	for _, node := range document.Nodes {
		if err := ctx.Err(); err != nil {
			return nil, xerror.WithOperation(operation, err)
		}
		if _, exists := nodes[node.ID]; exists || !execution.ValidNodeID(node.ID) || node.PostDelayMS < 0 || node.PostDelayMS > constants.MaxNodePostDelayMS {
			return nil, runnerError(operation, "runner_document_invalid")
		}
		nodes[node.ID] = node
	}
	if _, exists := nodes[document.EntryNodeID]; !exists {
		return nil, runnerError(operation, "runner_document_invalid")
	}
	routes, err := routing.New(ctx, *document)
	if err != nil {
		return nil, xerror.WithOperation(operation, err)
	}
	coordinator, err := attempts.New(attempts.Dependencies{
		Bindings:    dependencies.Bindings,
		Invoker:     dependencies.Invoker,
		Outputs:     dependencies.Outputs,
		Routes:      routes,
		Checkpoints: dependencies.Checkpoints,
		Artifacts:   dependencies.Artifacts,
		HTTP:        dependencies.HTTP,
		Uploader:    dependencies.Uploader,
		Now:         dependencies.Now,
	})
	if err != nil {
		return nil, xerror.WithOperation(operation, err)
	}
	return &Runner{entryNodeID: document.EntryNodeID, nodes: nodes, attempts: coordinator}, nil
}

// Run owns one new device execution. Its context belongs to the execution owner,
// not the HTTP request that admitted work. A nil error may accompany durable failure.
func (r *Runner) Run(ctx context.Context, request Request) (Result, error) {
	const operation = "run_device_workflow"
	if r == nil || r.attempts == nil || len(r.nodes) == 0 {
		return Result{}, runnerError(operation, "runner_dependencies_unavailable")
	}
	if !execution.ValidID(request.RunGroupID) || !execution.ValidID(request.DeviceExecutionID) ||
		strings.TrimSpace(request.ADBSerial) == "" || request.WorkflowInputs == nil ||
		!request.Variables.ValidFor(request.RunGroupID, request.DeviceExecutionID) {
		return Result{}, runnerError(operation, "runner_request_invalid")
	}
	state := request.State
	if state == nil {
		state = &Continuation{}
	}
	if err := state.Initialize(ctx, request, r.entryNodeID); err != nil {
		return Result{}, err
	}
	result := state.Result
	result.Parked = false
	postDelayBoundary := !state.PostDelayDue.IsZero()
	values := state.Values
	number, previousID, expected := state.Number, state.PreviousID, state.Expected
	defer func() {
		state.Result = result
		state.Number, state.PreviousID, state.Expected = number, previousID, expected
	}()
	parked := func() (Result, error) { result.Parked = true; return result, nil }
	for {
		if postDelayBoundary && result.LastAttempt.Finished && postDelayParked(request) {
			return parked()
		}
		if err := lifecycleError(ctx, request); err != nil {
			if postDelayBoundary && postDelayParked(request) {
				return parked()
			}
			return result, err
		}
		var pause <-chan struct{}
		if !state.PostDelayDue.IsZero() && request.PauseWake != nil {
			pause = request.PauseWake()
		}
		if request.BeforeAttempt != nil {
			resumed, err := request.BeforeAttempt(ctx, execution.Boundary{DeviceExecutionID: request.DeviceExecutionID,
				Status: expected, NextNodeID: result.NextNodeID, Sequence: result.LastAttempt.Sequence, AttemptID: result.LastAttempt.Ref.AttemptID})
			if err != nil {
				return result, xerror.WithOperation("await_attempt_permission", err)
			}
			if resumed {
				expected = constants.ExecutionQueued
			}
		}
		if !state.PostDelayDue.IsZero() {
			if !state.RetryDue.IsZero() {
				return result, runnerError(operation, "runner_pending_delay_invalid")
			}
			elapsed, err := waitPostDelay(ctx, request, pause, state.PostDelayDue)
			if err == xerror.ErrProductRunParked {
				return parked()
			}
			if err != nil {
				return result, xerror.WithOperation("wait_node_post_delay", err)
			}
			if elapsed {
				state.PostDelayDue = time.Time{}
			}
			continue // Recheck current lifecycle gates after every wakeup.
		}
		node, exists := r.nodes[result.NextNodeID]
		if !exists {
			return result, runnerError(operation, "runner_transition_invalid")
		}
		if request.Permission != nil {
			allowed, err := request.Permission(ctx, node.TimeoutMS, execution.Boundary{DeviceExecutionID: request.DeviceExecutionID, Status: expected, NextNodeID: result.NextNodeID, Sequence: result.LastAttempt.Sequence, AttemptID: result.LastAttempt.Ref.AttemptID})
			if err != nil {
				if postDelayBoundary && ctx.Err() != nil && errors.Is(err, ctx.Err()) && postDelayParked(request) {
					return parked()
				}
				return result, err
			}
			if !allowed {
				return parked()
			}
		}
		if !state.RetryDue.IsZero() {
			if err := waitRetry(ctx, request.Park, state.RetryDue); err != nil {
				if err == xerror.ErrProductRunParked {
					return parked()
				}
				return result, err
			}
			state.RetryDue = time.Time{}
		}
		id, err := uuid.NewRandom()
		if err != nil {
			return result, runnerError(operation, "runner_attempt_identity_unavailable")
		}
		if err := lifecycleError(ctx, request); err != nil {
			if postDelayBoundary && postDelayParked(request) {
				return parked()
			}
			return result, err
		}
		ref := execution.AttemptRef{RunGroupID: request.RunGroupID, DeviceExecutionID: request.DeviceExecutionID, NodeID: node.ID, AttemptID: id.String()}
		completed, err := r.attempts.Run(ctx, attempts.Request{Ref: ref, Node: node, ExpectedDeviceStatus: expected,
			ExpectedSequence: result.LastAttempt.Sequence,
			AttemptNumber:    number, PreviousAttemptID: previousID, ADBSerial: request.ADBSerial, Values: values,
			VariableStore: request.VariableStore, Control: request.Control, BeforeBegin: request.BeforeBegin, BeforeInvoke: request.BeforeInvoke})
		if completed.Parked && !completed.Began {
			return parked()
		}
		if !completed.Began && err != nil && postDelayBoundary && ctx.Err() != nil && errors.Is(err, ctx.Err()) && postDelayParked(request) {
			return parked()
		}
		postDelayBoundary = false
		result.LastAttempt = AttemptEvidence{Ref: ref, Began: completed.Began, Finished: completed.Finished, Sequence: completed.Sequence, Cursor: completed.Cursor}
		if err != nil {
			return result, xerror.WithOperation(operation, err)
		}
		if !completed.Began || !completed.Finished {
			return result, runnerError(operation, "runner_transition_invalid")
		}
		result.NextNodeID = completed.NextNodeID
		if completed.NextNodeID == "" {
			return terminalResult(result, node, completed)
		}
		if err := validContinuation(node, number, completed, r.nodes); err != nil {
			return result, err
		}
		if completed.Outcome.Status == constants.ExecutionSucceeded {
			if err := publishOutput(node.ID, completed.Outcome.Output, values.CommittedOutputs); err != nil {
				return result, err
			}
		}
		if completed.Retry != nil {
			state.RetryDue = time.Now().Add(time.Duration(completed.Retry.DelayMS) * time.Millisecond)
			number, previousID = number+1, ref.AttemptID
		} else {
			number, previousID = 1, ""
			state.RetryDue = time.Time{}
		}
		expected = constants.ExecutionRunning
		if completed.Outcome.Status == constants.ExecutionSucceeded && node.PostDelayMS > 0 {
			state.PostDelayDue = time.Now().Add(time.Duration(node.PostDelayMS) * time.Millisecond)
			postDelayBoundary = true
		}
		// Ordinary workers finish the retry gap before their next Pause boundary.
		// Parkable owners retain the absolute deadline in their continuation.
		if completed.Retry != nil && request.State == nil {
			if err := retry.Wait(ctx, completed.Retry.DelayMS); err != nil {
				return result, xerror.WithOperation(operation, err)
			}
			state.RetryDue = time.Time{}
		}
	}
}

// NodeTimeout reads immutable definition metadata while its owner holds the epoch.
func (r *Runner) NodeTimeout(id string) (int64, bool) {
	if r == nil {
		return 0, false
	}
	n, ok := r.nodes[id]
	return n.TimeoutMS, ok
}
