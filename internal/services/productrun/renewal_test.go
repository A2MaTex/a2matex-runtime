package productrun_test

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/A2MaTex/a2matex-runtime/internal/execution"
	"github.com/A2MaTex/a2matex-runtime/internal/handlers/registry"
	"github.com/A2MaTex/a2matex-runtime/internal/services/productrun"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
	xerror "github.com/A2MaTex/a2matex-runtime/pkg/x-error"
	"github.com/google/uuid"
)

func (f *fixture) renewal(t *testing.T, previous string, session string, sequence int64) productrun.RenewalRequest {
	t.Helper()
	parts := strings.Split(previous, ".")
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	must(t, err)
	var claims map[string]any
	must(t, json.Unmarshal(raw, &claims))
	claims["leaseId"] = uuid.NewString()
	claims["sequence"] = sequence
	claims["refreshAfter"] = claims["refreshAfter"].(float64) + 120
	claims["expiresAt"] = claims["expiresAt"].(float64) + 120
	raw, err = json.Marshal(claims)
	must(t, err)
	unsigned := parts[0] + "." + base64.RawURLEncoding.EncodeToString(raw)
	compact := unsigned + "." + base64.RawURLEncoding.EncodeToString(ed25519.Sign(f.signer, []byte(unsigned)))
	return productrun.RenewalRequest{RequestID: uuid.NewString(), RuntimeSessionID: session, Authorization: productrun.RenewalAuthorization{Lease: compact, ServerTime: time.Now().UTC().Format(constants.ExecutionTimestampLayout)}}
}
func waitSignal(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(3 * time.Second):
		t.Fatal("worker signal missing")
	}
}

func TestProtectedLoopRenewalPauseAndExpiry(t *testing.T) {
	for _, mode := range []string{"renew", "expire"} {
		t.Run(mode, func(t *testing.T) {
			f := setup(t, false, false)
			f.workflowChange = func(doc map[string]any) {
				nodes := doc["nodes"].([]any)
				first, body, last := nodes[0].(map[string]any)["id"], nodes[1].(map[string]any)["id"], nodes[len(nodes)-1].(map[string]any)["id"]
				n := nodes[1].(map[string]any)
				nodes[0].(map[string]any)["timeoutMs"] = 100
				n["timeoutMs"] = 100
				n["inputs"] = map[string]any{"durationMs": map[string]any{"source": "LITERAL", "value": 5}}
				id, rule := uuid.NewString(), uuid.NewString()
				switchNode := map[string]any{
					"id": id, "type": "flow.switch", "runtimeHandler": "flow.switch",
					"timeoutMs": 100, "retryPolicy": map[string]any{"maxAttempts": 1, "delayMs": 0},
					"errorPolicy": "STOP",
					"config":      map[string]any{"rules": []any{map[string]any{"id": rule, "operator": "IS_TRUE"}}},
					"inputs":      map[string]any{"value": map[string]any{"source": "LITERAL", "value": true}},
				}
				doc["nodes"] = append(nodes, switchNode)
				doc["minimumRuntimeVersion"] = "0.2.0"
				edge := func(a, b any, port string) map[string]any {
					return map[string]any{"id": uuid.NewString(), "sourceNodeId": a, "sourcePort": port, "targetNodeId": b}
				}
				doc["edges"] = []any{edge(first, body, "success"), edge(body, id, "success"), edge(id, body, rule), edge(id, last, "default")}
			}
			f.install(t, true) // Re-encrypt and bind the loop before preparing/signing its session.
			life := 6 * time.Second
			if mode == "expire" {
				life = 4 * time.Second
			}
			request := f.request(t, life, 1)
			result, err := f.service.Start(t.Context(), request)
			must(t, err)
			id := result.Snapshot.RunGroup.ID
			deadline := time.Now().Add(2 * time.Second)
			for f.calls.Load() < 3 {
				if time.Now().After(deadline) {
					t.Fatal("loop made no progress", f.calls.Load())
				}
				time.Sleep(time.Millisecond)
			}
			f.wait(t, id, constants.ExecutionPaused)
			if mode == "expire" {
				deadline = time.Now().Add(6 * time.Second)
				for {
					snap, err := f.service.ByID(t.Context(), id)
					if err != nil && !errors.Is(err, xerror.ErrProductRunUnavailable) {
						t.Fatal(err)
					}
					if err == nil && snap.Authorization.State == "EXPIRED" {
						break
					}
					if time.Now().After(deadline) {
						t.Fatal("expiry did not settle", snap)
					}
					time.Sleep(time.Millisecond)
				}
				before := f.calls.Load()
				time.Sleep(20 * time.Millisecond)
				if f.calls.Load() != before {
					t.Fatal("expired loop dispatched")
				}
				_, _, err = f.service.Action(t.Context(), id, constants.RunActionResume)
				if !errors.Is(err, xerror.ErrProductAuthorizationExpired) {
					t.Fatal(err)
				}
				return
			}
			before := f.calls.Load()
			renew := f.renewal(t, request.Authorization.Lease, request.RuntimeSessionID, 2)
			_, err = f.service.Renew(t.Context(), id, renew)
			must(t, err)
			deadline = time.Now().Add(2 * time.Second)
			for f.calls.Load() < before+2 {
				if time.Now().After(deadline) {
					t.Fatal("renewed loop did not continue")
				}
				time.Sleep(time.Millisecond)
			}
			_, _, err = f.service.Action(t.Context(), id, constants.RunActionPause)
			must(t, err)
			f.wait(t, id, constants.ExecutionPaused)
			before = f.calls.Load()
			renew = f.renewal(t, renew.Authorization.Lease, request.RuntimeSessionID, 3)
			_, err = f.service.Renew(t.Context(), id, renew)
			must(t, err)
			snap, err := f.service.ByID(t.Context(), id)
			must(t, err)
			time.Sleep(20 * time.Millisecond)
			if snap.RunGroup.Status != constants.ExecutionPaused || snap.Authorization.Sequence != 3 || f.calls.Load() != before || snap.Devices[0].ID != result.Snapshot.Devices[0].ID {
				t.Fatal("renewal reset run or cleared user Pause", snap)
			}
			_, _, err = f.service.Action(t.Context(), id, constants.RunActionCancel)
			mustTransition(t, err)
			f.wait(t, id, constants.ExecutionCancelled)
		})
	}
}
func TestProtectedPostDelayPauseRenewalAndExpiry(t *testing.T) {
	for _, mode := range []string{"pause-renew-cancel", "expiry"} {
		t.Run(mode, func(t *testing.T) {
			f := setup(t, false, false)
			f.workflowChange = func(doc map[string]any) {
				doc["minimumRuntimeVersion"] = "0.3.0"
				for _, raw := range doc["nodes"].([]any) {
					raw.(map[string]any)["timeoutMs"] = 100
				}
				node := doc["nodes"].([]any)[1].(map[string]any)
				node["postDelayMs"], node["timeoutMs"] = 10000, 100
				node["inputs"] = map[string]any{"durationMs": map[string]any{"source": "LITERAL", "value": 0}}
			}
			f.install(t, true)
			lifetime := time.Minute
			if mode == "expiry" {
				lifetime = 4 * time.Second
			}
			request := f.request(t, lifetime, 1)
			result, err := f.service.Start(t.Context(), request)
			must(t, err)
			id := result.Snapshot.RunGroup.ID
			waitSignal(t, f.entered)
			// A Pause during settling must join immediately, preserving the successful row.
			if mode == "pause-renew-cancel" {
				_, _, err = f.service.Action(t.Context(), id, constants.RunActionPause)
				must(t, err)
				f.wait(t, id, constants.ExecutionPaused)
				renew := f.renewal(t, request.Authorization.Lease, request.RuntimeSessionID, 2)
				_, err = f.service.Renew(t.Context(), id, renew)
				must(t, err)
				f.wait(t, id, constants.ExecutionPaused)
				_, _, err = f.service.Action(t.Context(), id, constants.RunActionResume)
				must(t, err)
				f.wait(t, id, constants.ExecutionRunning)
			} else {
				f.wait(t, id, constants.ExecutionPaused)
				deadline := time.Now().Add(5 * time.Second)
				for {
					snap, err := f.service.ByID(t.Context(), id)
					must(t, err)
					if snap.Authorization.State == "EXPIRED" {
						break
					}
					if time.Now().After(deadline) {
						t.Fatal("post-delay expiry did not settle", snap)
					}
					time.Sleep(time.Millisecond)
				}
			}
			var total, succeeded int
			must(t, f.store.DB().QueryRow(`SELECT count(*),sum(status='SUCCEEDED') FROM node_attempts WHERE device_execution_id=?`, result.Snapshot.Devices[0].ID).Scan(&total, &succeeded))
			if total != 2 || succeeded != 2 || f.calls.Load() != 1 {
				t.Fatal("post-delay duplicated or failed a completed visit", total, succeeded, f.calls.Load())
			}
			_, _, err = f.service.Action(t.Context(), id, constants.RunActionCancel)
			mustTransition(t, err)
			f.wait(t, id, constants.ExecutionCancelled)
		})
	}
}

func TestRenewalLiveReplayAndPrivacy(t *testing.T) {
	f := setup(t, false, true)
	request := f.request(t, time.Minute, 2)
	start, err := f.service.Start(t.Context(), request)
	must(t, err)
	id := start.Snapshot.RunGroup.ID
	waitSignal(t, f.entered)
	waitSignal(t, f.entered)
	before, err := f.owner.ProductAuthorization(t.Context(), id)
	must(t, err)
	initialNoop := productrun.RenewalRequest{RequestID: uuid.NewString(), RuntimeSessionID: request.RuntimeSessionID, Authorization: productrun.RenewalAuthorization{Lease: request.Authorization.Lease, ServerTime: request.Authorization.ServerTime}}
	_, err = f.service.Renew(t.Context(), id, initialNoop)
	must(t, err)
	initialState, err := f.owner.ProductAuthorization(t.Context(), id)
	must(t, err)
	if initialState != before {
		t.Fatal("unchanged initial grant reset controller")
	}
	renew := f.renewal(t, request.Authorization.Lease, request.RuntimeSessionID, 3) // skipped sequences are valid
	// Renewal has no package/graph access, including after the installation moved.
	must(t, os.RemoveAll(filepath.Join(f.packageRoot, productID)))
	view, err := f.service.Renew(t.Context(), id, renew)
	must(t, err)
	after, err := f.owner.ProductAuthorization(t.Context(), id)
	must(t, err)
	if view.Sequence != 3 || after.Generation != before.Generation || after.Revision <= before.Revision || !after.ExpiresAt.After(before.ExpiresAt) || f.calls.Load() != 2 {
		t.Fatal("grant not advanced in place", view, before, after)
	}
	renew.Authorization.ServerTime = "2026-01-01T00:00:00.000Z"
	replay, err := f.service.Renew(t.Context(), id, renew)
	must(t, err)
	if replay != view {
		t.Fatal("replay changed safe view", replay, view)
	}
	unchanged, err := f.owner.ProductAuthorization(t.Context(), id)
	must(t, err)
	if unchanged != after {
		t.Fatal("replay reset controller")
	}
	noop := renew
	noop.RequestID = uuid.NewString()
	_, err = f.service.Renew(t.Context(), id, noop)
	must(t, err)
	unchanged, err = f.owner.ProductAuthorization(t.Context(), id)
	must(t, err)
	if unchanged != after {
		t.Fatal("same grant changed controller")
	}
	changed := renew
	changed.Authorization.Lease += "x"
	if _, err = f.service.Renew(t.Context(), id, changed); !errors.Is(err, xerror.ErrProductRunConflict) {
		t.Fatal("changed retry accepted", err)
	}
	later := f.renewal(t, renew.Authorization.Lease, request.RuntimeSessionID, 4)
	_, err = f.service.Renew(t.Context(), id, later)
	must(t, err)
	if _, err = f.service.Renew(t.Context(), id, renew); !errors.Is(err, xerror.ErrProductRunConflict) {
		t.Fatal("superseded receipt accepted", err)
	}
	close(f.block)
	f.wait(t, id, constants.ExecutionSucceeded)
	ended, err := f.service.Renew(t.Context(), id, later)
	must(t, err)
	if ended.State != "ENDED" || f.calls.Load() != 2 {
		t.Fatal("terminal replay resurrected", ended)
	}
	f.service = productrun.New(nil, nil, nil, nil, f.repo, f.owner) // historical replay needs no private session/key/verifier
	_, err = f.service.Renew(t.Context(), id, later)
	must(t, err)
	fresh := later
	fresh.RequestID = uuid.NewString()
	if _, err = f.service.Renew(t.Context(), id, fresh); !errors.Is(err, xerror.ErrExecutionControlState) {
		t.Fatal(err)
	}
	var count int
	must(t, f.store.DB().QueryRow(`SELECT count(*) FROM product_authorization_mutations`).Scan(&count))
	if count != 4 {
		t.Fatal("duplicate receipt", count)
	}
	rows, err := f.store.DB().Query(`SELECT request_fingerprint,lease_id FROM product_authorization_mutations`)
	must(t, err)
	defer rows.Close()
	for rows.Next() {
		var digest, lease string
		must(t, rows.Scan(&digest, &lease))
		if len(digest) != 64 || !execution.ValidID(lease) || strings.Contains(digest, ".") {
			t.Fatal("unsafe receipt")
		}
	}
	must(t, rows.Err())
}
func TestRenewalBudgetHoldAndUserPause(t *testing.T) {
	for _, mode := range []string{"budget", "user pause", "draining"} {
		t.Run(mode, func(t *testing.T) {
			f := setup(t, mode == "budget", mode != "budget")
			life := time.Minute
			if mode == "budget" {
				life = 8 * time.Second
			}
			request := f.request(t, life, 2)
			result, err := f.service.Start(t.Context(), request)
			must(t, err)
			id := result.Snapshot.RunGroup.ID
			if mode == "budget" {
				f.wait(t, id, constants.ExecutionPaused)
			} else {
				waitSignal(t, f.entered)
				waitSignal(t, f.entered)
				_, _, err = f.service.Action(t.Context(), id, constants.RunActionPause)
				must(t, err)
				if mode == "user pause" {
					close(f.block)
					f.wait(t, id, constants.ExecutionPaused)
				}
			}
			renew := f.renewal(t, request.Authorization.Lease, request.RuntimeSessionID, 2)
			_, err = f.service.Renew(t.Context(), id, renew)
			must(t, err)
			if mode == "budget" {
				final := f.wait(t, id, constants.ExecutionSucceeded)
				if final.RunGroup.Summary.Succeeded != 2 || f.calls.Load() != 2 {
					t.Fatal("budget did not resume", final)
				}
				return
			}
			if mode == "draining" {
				close(f.block)
				f.wait(t, id, constants.ExecutionPaused)
			}
			snapshot, err := f.service.ByID(t.Context(), id)
			must(t, err)
			if snapshot.RunGroup.Status != constants.ExecutionPaused || snapshot.Authorization.Sequence != 2 || f.calls.Load() != 2 {
				t.Fatal("renewal cleared user pause", snapshot)
			}
			deadline := time.Now().Add(time.Second)
			for {
				_, _, err = f.service.Action(t.Context(), id, constants.RunActionResume)
				if err == nil {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal(err)
				}
				time.Sleep(time.Millisecond)
			}
			f.wait(t, id, constants.ExecutionSucceeded)
			if f.calls.Load() != 2 {
				t.Fatal("redispatched original action")
			}
		})
	}
}

type renewalFault struct {
	*fixture
	mode             string
	entered, release chan struct{}
	cancel           context.CancelFunc
	once             sync.Once
}

func (r *renewalFault) CommitProductRenewal(ctx context.Context, change execution.ProductRenewalChange) (execution.ProductRenewalAck, error) {
	if r.mode == "block" {
		r.once.Do(func() { close(r.entered) })
		select {
		case <-r.release:
		case <-ctx.Done():
			return execution.ProductRenewalAck{}, ctx.Err()
		}
	}
	if r.mode == "unknown rollback" {
		return execution.ProductRenewalAck{}, xerror.ErrExecutionCommitUnknown
	}
	if r.mode == "rollback" {
		return execution.ProductRenewalAck{}, xerror.ErrExecutionPersistence
	}
	ack, err := r.repo.CommitProductRenewal(ctx, change)
	if err == nil && r.mode == "late ack" {
		<-ctx.Done()
	}
	if err == nil && r.mode == "settling" {
		close(r.entered)
		<-r.release
	}
	if err == nil && r.mode == "wrong ack" {
		return execution.ProductRenewalAck{}, nil
	}
	if err == nil && r.cancel != nil {
		r.cancel()
	}
	if err == nil && r.mode == "unknown" {
		return execution.ProductRenewalAck{}, xerror.ErrExecutionCommitUnknown
	}
	return ack, err
}
func (r *renewalFault) LookupRequest(ctx context.Context, id string) (string, error) {
	return r.repo.LookupRequest(ctx, id)
}
func (r *renewalFault) Admit(ctx context.Context, a execution.Admission) (execution.AdmissionResult, error) {
	return r.repo.Admit(ctx, a)
}
func (r *renewalFault) SnapshotByID(ctx context.Context, id string) (execution.Snapshot, error) {
	return r.repo.SnapshotByID(ctx, id)
}
func (r *renewalFault) ActiveSnapshot(ctx context.Context) (execution.Snapshot, error) {
	return r.repo.ActiveSnapshot(ctx)
}
func (r *renewalFault) ProductAuthorizationState(ctx context.Context, id string) (execution.ProductAuthorizationState, error) {
	return r.repo.ProductAuthorizationState(ctx, id)
}
func (r *renewalFault) ProductMutationByRequest(ctx context.Context, id string) (execution.ProductMutation, bool, error) {
	return r.repo.ProductMutationByRequest(ctx, id)
}
func TestRenewalCommitOwnershipAndContention(t *testing.T) {
	for _, mode := range []string{"rollback", "unknown", "wrong ack", "disconnect", "block"} {
		t.Run(mode, func(t *testing.T) {
			f := setup(t, false, true)
			request := f.request(t, time.Minute, 1)
			started, err := f.service.Start(t.Context(), request)
			must(t, err)
			id := started.Snapshot.RunGroup.ID
			waitSignal(t, f.entered)
			fault := &renewalFault{fixture: f, mode: mode, entered: make(chan struct{}), release: make(chan struct{})}
			service := productrun.New(f.sessions, f.verifier, f.loader, f.admission, fault, f.owner)
			renew := f.renewal(t, request.Authorization.Lease, request.RuntimeSessionID, 2)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if mode == "disconnect" {
				fault.cancel = cancel
			}
			done := make(chan error, 1)
			go func() { _, err := service.Renew(ctx, id, renew); done <- err }()
			if mode == "block" {
				waitSignal(t, fault.entered)
				other := renew
				other.RequestID = uuid.NewString()
				if _, err = service.Renew(t.Context(), id, other); !errors.Is(err, xerror.ErrProductSessionBusy) {
					t.Fatal("contender not fenced", err)
				}
				close(fault.release)
			}
			err = <-done
			if mode == "rollback" {
				if !errors.Is(err, xerror.ErrExecutionPersistence) {
					t.Fatal(err)
				}
			} else if mode != "disconnect" {
				must(t, err)
			}
			auth, err := f.owner.ProductAuthorization(t.Context(), id)
			must(t, err)
			want := int64(2)
			if mode == "rollback" {
				want = 1
			}
			if auth.Sequence != want {
				t.Fatal("incorrect live install", auth)
			}
			if mode != "rollback" {
				_, err = service.Renew(t.Context(), id, renew)
				must(t, err)
			}
			close(f.block)
			f.wait(t, id, constants.ExecutionSucceeded)
		})
	}
}

func TestRenewalDuringRealBudgetDrainJoinsOriginalEpoch(t *testing.T) {
	f := setup(t, true, false)
	entered, release := make(chan struct{}), make(chan struct{})
	f.startHook = func(ctx context.Context, call registry.Invocation) error {
		if call.ADBSerial == "device-b" {
			close(entered)
			select {
			case <-release:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		select {
		case <-entered:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	request := f.request(t, 8*time.Second, 2)
	result, err := f.service.Start(t.Context(), request)
	must(t, err)
	id := result.Snapshot.RunGroup.ID
	deadline := time.Now().Add(time.Second)
	for {
		auth, err := f.owner.ProductAuthorization(t.Context(), id)
		must(t, err)
		if auth.BudgetBlocked {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("first member not budget-held")
		}
		time.Sleep(time.Millisecond)
	}
	renew := f.renewal(t, request.Authorization.Lease, request.RuntimeSessionID, 2)
	_, err = f.service.Renew(t.Context(), id, renew)
	must(t, err)
	if f.calls.Load() != 0 {
		t.Fatal("new epoch started before original action joined")
	}
	close(release)
	final := f.wait(t, id, constants.ExecutionSucceeded)
	if final.RunGroup.Summary.Succeeded != 2 || f.calls.Load() != 2 {
		t.Fatal("old park duplicated/lost workers", final, f.calls.Load())
	}
	var starts int
	must(t, f.store.DB().QueryRow(`SELECT count(*) FROM node_attempts WHERE node_id='start'`).Scan(&starts))
	if starts != 2 {
		t.Fatal("accepted Start redispatched", starts)
	}
}
func TestRenewalInsufficientExtensionStaysHeld(t *testing.T) {
	f := setup(t, true, false)
	request := f.request(t, 8*time.Second, 1)
	result, err := f.service.Start(t.Context(), request)
	must(t, err)
	id := result.Snapshot.RunGroup.ID
	f.wait(t, id, constants.ExecutionPaused)
	renew := f.renewal(t, request.Authorization.Lease, request.RuntimeSessionID, 2)
	parts := strings.Split(renew.Authorization.Lease, ".")
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	must(t, err)
	var claims map[string]any
	must(t, json.Unmarshal(raw, &claims))
	claims["refreshAfter"] = claims["refreshAfter"].(float64) - 119
	claims["expiresAt"] = claims["expiresAt"].(float64) - 119
	raw, err = json.Marshal(claims)
	must(t, err)
	unsigned := parts[0] + "." + base64.RawURLEncoding.EncodeToString(raw)
	renew.Authorization.Lease = unsigned + "." + base64.RawURLEncoding.EncodeToString(ed25519.Sign(f.signer, []byte(unsigned)))
	_, err = f.service.Renew(t.Context(), id, renew)
	mustTransition(t, err)
	deadline := time.Now().Add(time.Second)
	for {
		auth, err := f.owner.ProductAuthorization(t.Context(), id)
		must(t, err)
		if auth.BudgetBlocked {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("insufficient budget cleared hold")
		}
		time.Sleep(time.Millisecond)
	}
	if f.calls.Load() != 0 {
		t.Fatal("insufficient grant dispatched")
	}
	next := f.renewal(t, renew.Authorization.Lease, request.RuntimeSessionID, 3)
	_, err = f.service.Renew(t.Context(), id, next)
	must(t, err)
	f.wait(t, id, constants.ExecutionSucceeded)
	if f.calls.Load() != 1 {
		t.Fatal("invalid attempt consumed/duplicated")
	}
}

func TestRenewalCommitInstallViewsAndStop(t *testing.T) {
	for _, mode := range []string{"pause", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			f := setup(t, false, true)
			request := f.request(t, time.Minute, 1)
			started, err := f.service.Start(t.Context(), request)
			must(t, err)
			id := started.Snapshot.RunGroup.ID
			waitSignal(t, f.entered)
			fault := &renewalFault{fixture: f, mode: "settling", entered: make(chan struct{}), release: make(chan struct{})}
			service := productrun.New(f.sessions, f.verifier, f.loader, f.admission, fault, f.owner)
			renew := f.renewal(t, request.Authorization.Lease, request.RuntimeSessionID, 2)
			done := make(chan error, 1)
			go func() { _, err := service.Renew(t.Context(), id, renew); done <- err }()
			waitSignal(t, fault.entered)
			if _, err = service.ByID(t.Context(), id); !errors.Is(err, xerror.ErrProductRunUnavailable) {
				t.Fatal("mixed snapshot published", err)
			}
			if _, err = service.Renew(t.Context(), id, renew); !errors.Is(err, xerror.ErrProductRunUnavailable) {
				t.Fatal("receipt replay acknowledged uninstalled grant", err)
			}
			action := constants.RunActionPause
			if mode == "cancel" {
				action = constants.RunActionCancel
			}
			// Controls may acknowledge while the safe snapshot is temporarily unavailable.
			_, _, err = service.Action(t.Context(), id, action)
			if err != nil && !errors.Is(err, xerror.ErrProductRunUnavailable) {
				t.Fatal(err)
			}
			close(fault.release)
			must(t, <-done)
			if mode == "cancel" {
				f.wait(t, id, constants.ExecutionCancelled)
				return
			}
			close(f.block)
			snapshot := f.wait(t, id, constants.ExecutionPaused)
			if snapshot.Authorization.Sequence != 2 || snapshot.Authorization.State != "ACTIVE" {
				t.Fatal(snapshot)
			}
		})
	}
}
func TestRenewalUnknownRollbackFailsClosed(t *testing.T) {
	f := setup(t, false, true)
	f.expectFailure = true
	request := f.request(t, time.Minute, 1)
	started, err := f.service.Start(t.Context(), request)
	must(t, err)
	id := started.Snapshot.RunGroup.ID
	waitSignal(t, f.entered)
	fault := &renewalFault{fixture: f, mode: "unknown rollback"}
	service := productrun.New(f.sessions, f.verifier, f.loader, f.admission, fault, f.owner)
	renew := f.renewal(t, request.Authorization.Lease, request.RuntimeSessionID, 2)
	if _, err = service.Renew(t.Context(), id, renew); !errors.Is(err, xerror.ErrExecutionCommitUnknown) {
		t.Fatal("unknown outcome acknowledged", err)
	}
	state, err := f.repo.ProductAuthorizationState(t.Context(), id)
	must(t, err)
	if state.Provenance.Sequence != 1 {
		t.Fatal("optimistic extension")
	}
	_, found, err := f.repo.ProductMutationByRequest(t.Context(), renew.RequestID)
	must(t, err)
	if found {
		t.Fatal("uncommitted receipt escaped")
	}
	done := make(chan error, 1)
	go func() { done <- f.owner.Wait() }()
	select {
	case err = <-done:
		if err == nil {
			t.Fatal("unknown commit did not fence owner")
		}
	case <-time.After(time.Second):
		t.Fatal("failed owner did not stop")
	}
}

func TestRenewalStopJoinsPendingMutation(t *testing.T) {
	f := setup(t, false, true)
	request := f.request(t, time.Minute, 1)
	started, err := f.service.Start(t.Context(), request)
	must(t, err)
	id := started.Snapshot.RunGroup.ID
	waitSignal(t, f.entered)
	fault := &renewalFault{fixture: f, mode: "block", entered: make(chan struct{}), release: make(chan struct{})}
	service := productrun.New(f.sessions, f.verifier, f.loader, f.admission, fault, f.owner)
	renew := f.renewal(t, request.Authorization.Lease, request.RuntimeSessionID, 2)
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err = service.Renew(cancelled, id, renew); !errors.Is(err, context.Canceled) {
		t.Fatal("cancelled request accepted", err)
	}
	done := make(chan error, 1)
	go func() { _, err := service.Renew(t.Context(), id, renew); done <- err }()
	waitSignal(t, fault.entered)
	ctx, stop := context.WithTimeout(t.Context(), time.Second)
	defer stop()
	deadline, _ := ctx.Deadline()
	f.owner.PrepareStop(constants.ExecutionStopIntentional, deadline)
	must(t, f.owner.Shutdown(ctx))
	select {
	case err = <-done:
		if err == nil {
			t.Fatal("stopped write accepted")
		}
	case <-ctx.Done():
		t.Fatal("renewal did not join shutdown")
	}
	state, err := f.repo.ProductAuthorizationState(t.Context(), id)
	must(t, err)
	if state.Provenance.Sequence != 1 || state.Status != constants.ExecutionCancelled || f.calls.Load() != 1 {
		t.Fatal("stop lost authority", state, f.calls.Load())
	}
	_, found, err := f.repo.ProductMutationByRequest(t.Context(), renew.RequestID)
	must(t, err)
	if found {
		t.Fatal("receipt committed after stop")
	}
}

func TestRenewalLateCommitCannotReviveOldExpiredGrant(t *testing.T) {
	f := setup(t, true, false)
	f.expectFailure = true
	request := f.request(t, 4*time.Second, 1)
	started, err := f.service.Start(t.Context(), request)
	must(t, err)
	id := started.Snapshot.RunGroup.ID
	f.wait(t, id, constants.ExecutionPaused)
	fault := &renewalFault{fixture: f, mode: "late ack"}
	service := productrun.New(f.sessions, f.verifier, f.loader, f.admission, fault, f.owner)
	renew := f.renewal(t, request.Authorization.Lease, request.RuntimeSessionID, 2)
	// Commit is real; only the driver's acknowledgement is delayed until the old
	// bounded storage context expires. No sleep is used to guess the race order.
	if _, err = service.Renew(t.Context(), id, renew); !errors.Is(err, xerror.ErrExecutionCommitUnknown) {
		t.Fatal("late installation revived owner", err)
	}
	state, err := f.repo.ProductAuthorizationState(t.Context(), id)
	must(t, err)
	if state.Provenance.Sequence != 2 || f.calls.Load() != 0 {
		t.Fatal("committed history lost or action dispatched", state)
	}
	receipt, found, err := f.repo.ProductMutationByRequest(t.Context(), renew.RequestID)
	must(t, err)
	if !found || receipt.Sequence != 2 {
		t.Fatal("confirmed receipt lost")
	}
	done := make(chan error, 1)
	go func() { done <- f.owner.Wait() }()
	select {
	case err = <-done:
		if err == nil {
			t.Fatal("late install not fenced")
		}
	case <-time.After(time.Second):
		t.Fatal("expiry/renewal cleanup self-joined")
	}
}

func (r *renewalFault) CommitProductReauthorization(ctx context.Context, c execution.ProductRenewalChange) (execution.ProductRenewalAck, error) {
	return r.repo.CommitProductReauthorization(ctx, c)
}
