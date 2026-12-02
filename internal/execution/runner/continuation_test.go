package runner

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/A2MaTex/a2matex-runtime/internal/execution"
	"github.com/A2MaTex/a2matex-runtime/internal/execution/attempts"
	"github.com/A2MaTex/a2matex-runtime/internal/execution/ir"
	"github.com/A2MaTex/a2matex-runtime/internal/execution/outcomes"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
	xerror "github.com/A2MaTex/a2matex-runtime/pkg/x-error"
)

func TestPostDelayTimingAndParkedContinuation(t *testing.T) {
	for _, paused := range []time.Duration{0, 3 * time.Second, 8 * time.Second} {
		t.Run(paused.String(), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := makeRunner(t, document(t))
				n := r.nodes["producer"]
				n.PostDelayMS = 5000
				r.nodes[n.ID] = n
				end := r.nodes["end"]
				end.PostDelayMS = constants.MaxNodePostDelayMS
				r.nodes[end.ID] = end
				req := request()
				req.State = &Continuation{}
				park := make(chan struct{})
				req.Park = park
				calls := 0
				r.attempts = attemptFunc(func(_ context.Context, call attempts.Request) (attempts.Result, error) {
					calls++
					if call.Node.ID == "producer" && paused > 0 {
						close(park)
					}
					return success(call, int64(calls)), nil
				})
				started := time.Now()
				got, err := r.Run(t.Context(), req)
				if paused > 0 {
					if err != nil || !got.Parked || calls != 2 || !got.LastAttempt.Finished || got.NextNodeID != "consumer" || req.State.PostDelayDue.IsZero() || req.State.Values.CommittedOutputs["producer"] == nil {
						t.Fatal(got, err)
					}
					time.Sleep(paused)
					req.Park = nil
					req.State.Resume()
					got, err = r.Run(t.Context(), req)
				}
				if err != nil || got.DeviceStatus != constants.ExecutionSucceeded || calls != 4 || time.Since(started) != max(5*time.Second, paused) {
					t.Fatal(got, err, calls, time.Since(started))
				}
				req.State.Close()
				if !req.State.PostDelayDue.IsZero() {
					t.Fatal("deadline retained after close")
				}
			})
		})
	}
}

func TestPostDelayRepeatedVisitsAndFailureRouting(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := makeRunner(t, document(t))
		n := r.nodes["producer"]
		n.PostDelayMS = 1000
		r.nodes[n.ID] = n
		req := request()
		calls, visits := 0, 0
		r.attempts = attemptFunc(func(_ context.Context, call attempts.Request) (attempts.Result, error) {
			calls++
			result := success(call, int64(calls))
			if call.Node.ID == "producer" {
				visits++
			}
			if call.Node.ID == "consumer" && visits < 3 {
				result.NextNodeID = "producer"
			}
			return result, nil
		})
		started := time.Now()
		got, err := r.Run(t.Context(), req)
		if err != nil || got.DeviceStatus != constants.ExecutionSucceeded || visits != 3 || time.Since(started) != 3*time.Second {
			t.Fatal(got, err, visits, time.Since(started))
		}
	})
	for _, mode := range []string{"retry", "handled error", "uncertain finish"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := makeRunner(t, document(t))
				n := r.nodes["producer"]
				n.PostDelayMS = 1000
				n.RetryPolicy = ir.RetryPolicy{MaxAttempts: 2, DelayMS: 500}
				r.nodes[n.ID] = n
				calls, visits := 0, 0
				r.attempts = attemptFunc(func(_ context.Context, call attempts.Request) (attempts.Result, error) {
					calls++
					result := success(call, int64(calls))
					if call.Node.ID == "producer" {
						visits++
						if visits == 1 {
							if mode == "uncertain finish" {
								return attempts.Result{Began: true}, xerror.ErrExecutionCommitUnknown
							}
							result.Outcome = outcomes.Result{Status: constants.ExecutionFailed, Error: &xerror.CommandError{Code: constants.CommandStartFailed, Message: "controlled", Retryable: true}}
							if mode == "retry" {
								result.NextNodeID = call.Node.ID
								result.Retry = &execution.RetryDecision{MaxAttempts: 2, DelayMS: 500}
							}
						}
					}
					return result, nil
				})
				started := time.Now()
				_, err := r.Run(t.Context(), request())
				want := time.Duration(0)
				if mode == "retry" {
					want = 1500 * time.Millisecond
				}
				if time.Since(started) != want || (mode == "uncertain finish" && !errors.Is(err, xerror.ErrExecutionCommitUnknown)) || (mode != "uncertain finish" && err != nil) {
					t.Fatal(err, time.Since(started), want)
				}
			})
		})
	}
}

func TestPostDelayEpochCancellationAndActualStop(t *testing.T) {
	for _, stop := range []bool{false, true} {
		t.Run(map[bool]string{false: "expiry", true: "cancel"}[stop], func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := makeRunner(t, document(t))
				n := r.nodes["producer"]
				n.PostDelayMS = 5000
				r.nodes[n.ID] = n
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				req := request()
				req.State = &Continuation{}
				park := make(chan struct{})
				req.Park = park
				req.Control = func() attempts.Control { return attempts.Control{GroupCancellation: stop && ctx.Err() != nil} }
				calls := 0
				r.attempts = attemptFunc(func(_ context.Context, call attempts.Request) (attempts.Result, error) {
					calls++
					return success(call, int64(calls)), nil
				})
				go func() { time.Sleep(time.Second); close(park); cancel() }()
				got, err := r.Run(ctx, req)
				if calls != 2 || !got.LastAttempt.Finished || req.State.PostDelayDue.IsZero() || (stop && (!errors.Is(err, context.Canceled) || got.Parked)) || (!stop && (err != nil || !got.Parked)) {
					t.Fatal(got, err, calls)
				}
			})
		})
	}
}

func TestPostDelayPauseWakeRetainsDeadline(t *testing.T) {
	for _, duration := range []time.Duration{3 * time.Second, 8 * time.Second} {
		t.Run(duration.String(), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := makeRunner(t, document(t))
				node := r.nodes["producer"]
				node.PostDelayMS = 5000
				r.nodes[node.ID] = node
				req := request()
				wake, resume := make(chan struct{}), make(chan struct{})
				req.PauseWake = func() <-chan struct{} { return wake }
				req.BeforeAttempt = func(ctx context.Context, boundary execution.Boundary) (bool, error) {
					select {
					case <-wake:
						if boundary.NextNodeID != "consumer" || boundary.Sequence != 2 {
							t.Fatal("wrong pause boundary", boundary)
						}
						select {
						case <-ctx.Done():
							return false, ctx.Err()
						case <-resume:
						}
						wake = make(chan struct{})
						return true, nil
					default:
						return false, nil
					}
				}
				calls := 0
				r.attempts = attemptFunc(func(_ context.Context, call attempts.Request) (attempts.Result, error) {
					calls++
					if call.Node.ID == "consumer" && call.ExpectedDeviceStatus != constants.ExecutionQueued {
						t.Fatal("Resume status lost")
					}
					return success(call, int64(calls)), nil
				})
				go func() { time.Sleep(time.Second); close(wake); time.Sleep(duration); close(resume) }()
				started := time.Now()
				got, err := r.Run(t.Context(), req)
				if err != nil || got.DeviceStatus != constants.ExecutionSucceeded || calls != 4 || time.Since(started) != max(5*time.Second, time.Second+duration) {
					t.Fatal(got, err, calls, time.Since(started))
				}
			})
		})
	}
}

func TestGraphFreeParkResumeKeepsOutputsAndPosition(t *testing.T) {
	doc := document(t)
	r := makeRunner(t, doc)
	req := request()
	req.State = &Continuation{}
	calls := 0
	hold := true
	r.attempts = attemptFunc(func(_ context.Context, call attempts.Request) (attempts.Result, error) {
		calls++
		if call.ExpectedSequence != int64(calls-1) {
			t.Fatalf("sequence lost across park/resume: got %d, want %d", call.ExpectedSequence, calls-1)
		}
		return success(call, int64(calls)), nil
	})
	req.Permission = func(_ context.Context, _ int64, b execution.Boundary) (bool, error) {
		return b.NextNodeID != "consumer" || !hold, nil
	}
	got, err := r.Run(t.Context(), req)
	if err != nil || !got.Parked || calls != 2 || req.State.Values.CommittedOutputs["producer"] == nil || req.State.Result.NextNodeID != "consumer" {
		t.Fatal(got, err, calls)
	}
	hold = false
	req.State.Resume()
	got, err = r.Run(t.Context(), req)
	if err != nil || got.DeviceStatus != constants.ExecutionSucceeded || calls != 4 {
		t.Fatal(got, err, calls)
	}
	req.State.Close()
	if req.State.Values.WorkflowInputs != nil || req.State.Values.CommittedOutputs != nil {
		t.Fatal("state retained")
	}
}
func TestPendingRetryParksWithoutRestartingBackoff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := makeRunner(t, document(t))
		req := request()
		req.State = &Continuation{}
		park := make(chan struct{})
		req.Park = park
		calls := 0
		r.attempts = attemptFunc(func(_ context.Context, call attempts.Request) (attempts.Result, error) {
			calls++
			if call.ExpectedSequence != int64(calls-1) {
				t.Fatalf("sequence lost across park/resume: got %d, want %d", call.ExpectedSequence, calls-1)
			}
			if calls == 2 {
				return attempts.Result{Began: true, Finished: true, Sequence: 2, Cursor: "10", NextNodeID: call.Node.ID, Outcome: outcomes.Result{Status: constants.ExecutionFailed, Error: &xerror.CommandError{Code: constants.CommandFailed, Message: "controlled", Retryable: true}}, Retry: &execution.RetryDecision{MaxAttempts: int(call.Node.RetryPolicy.MaxAttempts), DelayMS: int(call.Node.RetryPolicy.DelayMS)}}, nil
			}
			return success(call, int64(calls)), nil
		})
		// Use the existing valid retry policy and force the pause during its wait.
		n := r.nodes["producer"]
		n.RetryPolicy = ir.RetryPolicy{MaxAttempts: 2, DelayMS: 5000}
		r.nodes[n.ID] = n
		close(park)
		got, err := r.Run(t.Context(), req)
		if err != nil || !got.Parked || req.State.Number != 2 || req.State.PreviousID == "" {
			t.Fatal(got, err, req.State.Number)
		}
		due := req.State.RetryDue
		time.Sleep(3 * time.Second)
		req.Park = nil
		req.State.Resume()
		got, err = r.Run(t.Context(), req)
		if err != nil || got.DeviceStatus != constants.ExecutionSucceeded || time.Now().Before(due) || time.Now().After(due) {
			t.Fatal(got, err, time.Now(), due)
		}
	})
}

func TestQueuedContinuationOwnsInputsBeforeFirstEpoch(t *testing.T) {
	req := request()
	state := &Continuation{}
	if err := state.Initialize(t.Context(), req, "start"); err != nil {
		t.Fatal(err)
	}
	if state.Result.NextNodeID != "start" || state.Expected != constants.ExecutionQueued || state.Number != 1 {
		t.Fatal("queued position lost")
	}
	req.WorkflowInputs["duration"][0] = '9'
	if string(state.Values.WorkflowInputs["duration"]) != "7" {
		t.Fatal("queued input aliases preparation")
	}
	state.Close()
	if state.Values.WorkflowInputs != nil {
		t.Fatal("queued input retained")
	}
}
