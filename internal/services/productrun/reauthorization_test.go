package productrun_test

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/A2MaTex/a2matex-runtime/internal/execution"
	"github.com/A2MaTex/a2matex-runtime/internal/execution/runner"
	"github.com/A2MaTex/a2matex-runtime/internal/handlers/registry"
	"github.com/A2MaTex/a2matex-runtime/internal/repositories"
	"github.com/A2MaTex/a2matex-runtime/internal/services/executionlifecycle"
	"github.com/A2MaTex/a2matex-runtime/internal/services/productrun"
	"github.com/A2MaTex/a2matex-runtime/internal/services/productsession"
	"github.com/A2MaTex/a2matex-runtime/internal/services/productworkflow"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
	xerror "github.com/A2MaTex/a2matex-runtime/pkg/x-error"
	"github.com/google/uuid"
)

func (f *fixture) waitExpired(t *testing.T, id string) productrun.Snapshot {
	t.Helper()
	deadline := time.Now().Add(7 * time.Second)
	for {
		snap, err := f.service.ByID(t.Context(), id)
		if err == nil && snap.Authorization.State == "EXPIRED" && snap.RunGroup.Status == constants.ExecutionPaused {
			return snap
		}
		if err != nil && !errors.Is(err, xerror.ErrProductRunUnavailable) {
			t.Fatal(err)
		}
		if time.Now().After(deadline) {
			t.Fatal("expiry did not settle", snap, err)
		}
		time.Sleep(time.Millisecond)
	}
}
func (f *fixture) reauthorization(t *testing.T, previous string, id string, lifetime time.Duration) productrun.ReauthorizationRequest {
	t.Helper()
	prepared, err := f.sessions.Prepare(t.Context(), productsession.Request{RequestID: uuid.NewString(), Purpose: constants.ProductSessionReauthorize, RunGroupID: id, DirectoryHeaderValues: []string{url.PathEscape(f.packageRoot)}, PackageRef: f.ref, PackageHash: f.hash, LauncherVersion: "0.2.0"})
	must(t, err)
	fresh := f.authorize(t, prepared, lifetime, 1)
	oldParts, newParts := strings.Split(previous, "."), strings.Split(fresh.Authorization.Lease, ".")
	oldRaw, err := base64.RawURLEncoding.DecodeString(oldParts[1])
	must(t, err)
	newRaw, err := base64.RawURLEncoding.DecodeString(newParts[1])
	must(t, err)
	var oldClaims, newClaims map[string]any
	must(t, json.Unmarshal(oldRaw, &oldClaims))
	must(t, json.Unmarshal(newRaw, &newClaims))
	for _, key := range []string{"userId", "entitlementId", "leaseFamilyId"} {
		newClaims[key] = oldClaims[key]
	}
	newClaims["sequence"] = oldClaims["sequence"].(float64) + 2 // Backend can be ahead of locally accepted grants.
	newRaw, err = json.Marshal(newClaims)
	must(t, err)
	unsigned := newParts[0] + "." + base64.RawURLEncoding.EncodeToString(newRaw)
	fresh.Authorization.Lease = unsigned + "." + base64.RawURLEncoding.EncodeToString(ed25519.Sign(f.signer, []byte(unsigned)))
	return productrun.ReauthorizationRequest{RequestID: fresh.RequestID, RuntimeSessionID: fresh.RuntimeSessionID, Directory: f.packageRoot, Authorization: fresh.Authorization}
}

func TestJ14ContinuationAcrossTwoExpiries(t *testing.T) {
	f := setup(t, false, false)
	f.delayHook = func(ctx context.Context, _ registry.Invocation) (map[string]any, error) {
		value := 0
		if f.calls.Load() > 2 {
			value = 1
		}
		return map[string]any{"durationMs": value}, ctx.Err()
	}
	f.workflowChange = func(doc map[string]any) {
		doc["minimumRuntimeVersion"] = "0.3.0"
		doc["inputSchema"] = map[string]any{"type": "object", "properties": map[string]any{"seed": map[string]any{"type": "number"}}, "required": []string{"seed"}, "additionalProperties": false}
		nodes := doc["nodes"].([]any)
		for _, n := range nodes {
			n.(map[string]any)["timeoutMs"] = 100
		}
		wait := nodes[1].(map[string]any)
		wait["inputs"] = map[string]any{"durationMs": map[string]any{"source": "FLOW_VARIABLE", "name": "seed"}}
		wait["postDelayMs"] = 4000
		node := func(id, typ string, config, inputs map[string]any) map[string]any {
			return map[string]any{"id": id, "type": typ, "runtimeHandler": typ, "timeoutMs": 100, "retryPolicy": map[string]any{"maxAttempts": 1, "delayMs": 0}, "errorPolicy": "STOP", "config": config, "inputs": inputs}
		}
		nodes = append(nodes, node("flow", "flow.set_variable", map[string]any{"scope": "FLOW", "name": "seed"}, map[string]any{"value": map[string]any{"source": "WORKFLOW_INPUT", "inputName": "seed"}}), node("global", "flow.set_variable", map[string]any{"scope": "RUN_GROUP", "name": "seed"}, map[string]any{"value": map[string]any{"source": "FLOW_VARIABLE", "name": "seed"}}), node("output", "flow.set_variable", map[string]any{"scope": "FLOW", "name": "result"}, map[string]any{"value": map[string]any{"source": "NODE_OUTPUT", "nodeId": "wait", "field": "durationMs"}}))
		rule := "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
		nodes = append(nodes, node("switch", "flow.switch", map[string]any{"rules": []any{map[string]any{"id": rule, "operator": "EQ"}}}, map[string]any{"value": map[string]any{"source": "FLOW_VARIABLE", "name": "result"}, rule: map[string]any{"source": "GLOBAL_VARIABLE", "name": "seed"}}))
		doc["nodes"] = nodes
		var edges []any
		for i, pair := range [][2]string{{"start", "flow"}, {"flow", "global"}, {"global", "wait"}, {"wait", "output"}, {"output", "switch"}} {
			edges = append(edges, map[string]any{"id": string(rune('a' + i)), "sourceNodeId": pair[0], "sourcePort": "success", "targetNodeId": pair[1]})
		}
		edges = append(edges, map[string]any{"id": "back", "sourceNodeId": "switch", "sourcePort": rule, "targetNodeId": "wait"}, map[string]any{"id": "exit", "sourceNodeId": "switch", "sourcePort": "default", "targetNodeId": "end"})
		doc["edges"] = edges
	}
	f.install(t, true)
	request := f.request(t, 4*time.Second, 2)
	for i := range request.Devices {
		request.Devices[i].Inputs = json.RawMessage(`{"seed":0}`)
	}
	started, err := f.service.Start(t.Context(), request)
	must(t, err)
	id := started.Snapshot.RunGroup.ID
	f.waitExpired(t, id)
	if f.calls.Load() != 2 {
		t.Fatal("initial actions not completed", f.calls.Load())
	}
	// Availability at recovery is a dispatch concern, not a fresh all-device admission.
	f.source.offline = true
	first := f.reauthorization(t, request.Authorization.Lease, id, 4*time.Second)
	_, err = f.service.Reauthorize(t.Context(), id, first)
	mustTransition(t, err)
	f.waitExpired(t, id)
	second := f.reauthorization(t, first.Authorization.Lease, id, time.Minute)
	_, err = f.service.Reauthorize(t.Context(), id, second)
	mustTransition(t, err)
	final := f.wait(t, id, constants.ExecutionSucceeded)
	if len(final.Devices) != 2 || final.Devices[0].ID != started.Snapshot.Devices[0].ID || final.Devices[1].ID != started.Snapshot.Devices[1].ID || f.calls.Load() != 4 || final.Authorization.Sequence != 5 {
		t.Fatal("continuations or identities reset", final, f.calls.Load())
	}
	var starts, waits, outputs, active int
	must(t, f.store.DB().QueryRow(`SELECT sum(node_id='start'),sum(node_id='wait'),sum(node_id='output') FROM node_attempts`).Scan(&starts, &waits, &outputs))
	must(t, f.store.DB().QueryRow(`SELECT count(*) FROM execution_events WHERE event_type='AUTHORIZATION_STATE_CHANGED' AND json_extract(payload_json,'$.state')='ACTIVE'`).Scan(&active))
	if starts != 2 || waits != 4 || outputs != 4 || active != 3 {
		t.Fatal("completed action repeated or acceptance event lost", starts, waits, outputs, active)
	}
	// Replay is history-only, even after removing the encrypted file and consuming its key.
	must(t, os.Remove(filepath.Join(f.packageRoot, filepath.FromSlash(f.ref))))
	before, _ := f.repo.EventWatermark(t.Context())
	_, err = f.service.Reauthorize(t.Context(), id, second)
	must(t, err)
	after, _ := f.repo.EventWatermark(t.Context())
	if before != after {
		t.Fatal("replay wrote journal")
	}
	if _, err = f.service.Reauthorize(t.Context(), id, first); !errors.Is(err, xerror.ErrProductRunConflict) {
		t.Fatal("superseded receipt accepted", err)
	}
	changed := second
	changed.Directory = t.TempDir()
	if _, err = f.service.Reauthorize(t.Context(), id, changed); !errors.Is(err, xerror.ErrProductRunConflict) {
		t.Fatal("changed root accepted", err)
	}
	changed = second
	changed.Authorization.KeyEnvelope = append(json.RawMessage(nil), second.Authorization.KeyEnvelope...)
	var env map[string]string
	must(t, json.Unmarshal(changed.Authorization.KeyEnvelope, &env))
	env["encryptedKey"] = strings.Repeat("A", 512)
	changed.Authorization.KeyEnvelope, _ = json.Marshal(env)
	if _, err = f.service.Reauthorize(t.Context(), id, changed); !errors.Is(err, xerror.ErrProductRunConflict) {
		t.Fatal("changed ciphertext accepted", err)
	}
}

type reauthorizationFault struct {
	*repositories.ExecutionRepository
	*fixture
	mode             string
	entered, release chan struct{}
	cancel           context.CancelFunc
}

func (r *reauthorizationFault) CommitProductReauthorization(ctx context.Context, c execution.ProductRenewalChange) (execution.ProductRenewalAck, error) {
	if r.mode == "cancel before" {
		close(r.entered)
		<-ctx.Done()
		return execution.ProductRenewalAck{}, ctx.Err()
	}
	if r.mode == "rollback" {
		return execution.ProductRenewalAck{}, xerror.ErrExecutionPersistence
	}
	if r.mode == "unknown rollback" {
		return execution.ProductRenewalAck{}, xerror.ErrExecutionCommitUnknown
	}
	ack, err := r.repo.CommitProductReauthorization(ctx, c)
	if err != nil {
		return ack, err
	}
	if r.mode == "late ack" {
		<-ctx.Done()
	}
	if r.cancel != nil {
		r.cancel()
	}
	if r.mode == "block" {
		close(r.entered)
		<-r.release
	}
	if r.mode == "unknown" {
		return ack, xerror.ErrExecutionCommitUnknown
	}
	if r.mode == "wrong ack" {
		return execution.ProductRenewalAck{}, nil
	}
	return ack, nil
}
func TestJ14ReauthorizationCommitAndStop(t *testing.T) {
	for _, mode := range []string{"unknown", "wrong ack", "disconnect", "rollback", "unknown rollback", "cancel", "shutdown", "user pause", "late ack", "cancel before"} {
		t.Run(mode, func(t *testing.T) {
			f := setup(t, true, false)
			request := f.request(t, 4*time.Second, 1)
			started, err := f.service.Start(t.Context(), request)
			must(t, err)
			id := started.Snapshot.RunGroup.ID
			f.wait(t, id, constants.ExecutionPaused)
			if mode == "user pause" {
				_, _, err = f.service.Action(t.Context(), id, constants.RunActionPause)
				must(t, err)
			}
			f.waitExpired(t, id)
			lifetime := 3 * time.Minute
			if mode == "late ack" {
				lifetime = 4 * time.Second
			}
			r := f.reauthorization(t, request.Authorization.Lease, id, lifetime)
			fault := &reauthorizationFault{ExecutionRepository: f.repo, fixture: f, mode: mode, entered: make(chan struct{}), release: make(chan struct{})}
			service := productrun.New(f.sessions, f.verifier, f.loader, f.admission, fault, f.owner)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if mode == "disconnect" {
				fault.cancel = cancel
			}
			if mode == "cancel" || mode == "shutdown" {
				fault.mode = "block"
			}
			if mode == "unknown rollback" || mode == "late ack" {
				f.expectFailure = true
			}
			done := make(chan error, 1)
			go func() { _, err := service.Reauthorize(ctx, id, r); done <- err }()
			if fault.mode == "block" || mode == "cancel before" {
				waitSignal(t, fault.entered)
				if _, err = service.ByID(t.Context(), id); mode != "cancel before" && !errors.Is(err, xerror.ErrProductRunUnavailable) {
					t.Fatal("uninstalled session exposed", err)
				}
				other := r
				other.RequestID = uuid.NewString()
				if _, err = service.Reauthorize(t.Context(), id, other); err == nil {
					t.Fatal("competing mutation accepted")
				}
				if mode == "cancel" || mode == "cancel before" {
					_, _, err = f.service.Action(t.Context(), id, constants.RunActionCancel)
					mustTransition(t, err)
				} else {
					f.owner.PrepareStop(constants.ExecutionStopIntentional, time.Now().Add(3*time.Second))
				}
				close(fault.release)
			}
			err = <-done
			if mode == "late ack" {
				if !errors.Is(err, xerror.ErrExecutionCommitUnknown) || f.calls.Load() != 0 {
					t.Fatal("expired installation not fenced", err)
				}
				return
			}
			if mode == "cancel before" {
				if err == nil {
					t.Fatal("cancelled precommit operation accepted")
				}
				f.wait(t, id, constants.ExecutionCancelled)
				return
			}
			if mode == "rollback" || mode == "unknown rollback" {
				if err == nil {
					t.Fatal("failed commit accepted")
				}
				_, found, readErr := f.repo.ProductMutationByRequest(t.Context(), r.RequestID)
				must(t, readErr)
				if found {
					t.Fatal("rolled back receipt present")
				}
				if mode == "rollback" {
					f.waitExpired(t, id)
				}
				return
			}
			if mode != "disconnect" || !errors.Is(err, context.Canceled) {
				mustTransition(t, err)
			}
			if mode == "shutdown" {
				ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
				defer cancel()
				must(t, f.owner.Shutdown(ctx))
			}
			if mode == "cancel" || mode == "shutdown" {
				f.wait(t, id, constants.ExecutionCancelled)
				if f.calls.Load() != 0 {
					t.Fatal("stopped replacement dispatched")
				}
				return
			}
			if mode == "user pause" {
				final := f.wait(t, id, constants.ExecutionPaused)
				time.Sleep(10 * time.Millisecond)
				if final.Authorization.State != "ACTIVE" || f.calls.Load() != 0 {
					t.Fatal("explicit Pause lost", final)
				}
				_, _, err = f.service.Action(t.Context(), id, constants.RunActionResume)
				mustTransition(t, err)
			}
			f.wait(t, id, constants.ExecutionSucceeded)
			if f.calls.Load() != 1 {
				t.Fatal("action repeated", f.calls.Load())
			}
			_, err = service.Reauthorize(t.Context(), id, r)
			must(t, err)
		})
	}
}

func TestJ14RetryAndTerminalPeer(t *testing.T) {
	for _, mode := range []string{"retry deadline", "terminal peer"} {
		t.Run(mode, func(t *testing.T) {
			f := setup(t, false, false)
			count := 1
			if mode == "terminal peer" {
				count = 2
				f.startHook = func(_ context.Context, call registry.Invocation) error {
					if call.ADBSerial == "device-b" {
						return xerror.CommandError{Code: constants.CommandFailed, Message: "controlled terminal peer"}
					}
					return nil
				}
			} else {
				f.delayHook = func(ctx context.Context, _ registry.Invocation) (map[string]any, error) {
					if f.calls.Load() == 1 {
						return nil, xerror.CommandError{Code: constants.CommandStartFailed, Message: "controlled retry", Retryable: true}
					}
					return map[string]any{"durationMs": 0}, ctx.Err()
				}
			}
			f.workflowChange = func(doc map[string]any) {
				nodes := doc["nodes"].([]any)
				for _, n := range nodes {
					n.(map[string]any)["timeoutMs"] = 100
				}
				wait := nodes[1].(map[string]any)
				if mode == "retry deadline" {
					wait["retryPolicy"] = map[string]any{"maxAttempts": 2, "delayMs": 6000}
					wait["inputs"] = map[string]any{"durationMs": map[string]any{"source": "LITERAL", "value": 0}}
				} else {
					wait["timeoutMs"] = 60000
				}
			}
			f.install(t, true)
			request := f.request(t, 4*time.Second, count)
			result, err := f.service.Start(t.Context(), request)
			must(t, err)
			id := result.Snapshot.RunGroup.ID
			expired := f.waitExpired(t, id)
			if mode == "terminal peer" && expired.RunGroup.Summary.Failed != 1 {
				t.Fatal("peer not terminal", expired)
			}
			r := f.reauthorization(t, request.Authorization.Lease, id, 3*time.Minute)
			_, err = f.service.Reauthorize(t.Context(), id, r)
			mustTransition(t, err)
			want := constants.ExecutionSucceeded
			if mode == "terminal peer" {
				want = constants.ExecutionFailed
			}
			final := f.wait(t, id, want)
			if mode == "retry deadline" {
				var maxAttempt int
				must(t, f.store.DB().QueryRow(`SELECT max(attempt_number) FROM node_attempts WHERE node_id='wait'`).Scan(&maxAttempt))
				if maxAttempt != 2 || f.calls.Load() != 2 {
					t.Fatal("retry identity reset", maxAttempt, f.calls.Load())
				}
			} else if final.RunGroup.Summary.Failed != 1 || final.RunGroup.Summary.Succeeded != 1 || f.calls.Load() != 1 {
				t.Fatal("terminal peer restarted", final, f.calls.Load())
			}
		})
	}
}

func TestJ14BusyContenderCannotRetireOwnersPendingKey(t *testing.T) {
	f := setup(t, true, false)
	initial := f.request(t, 4*time.Second, 1)
	started, err := f.service.Start(t.Context(), initial)
	must(t, err)
	id := started.Snapshot.RunGroup.ID
	f.waitExpired(t, id)
	request := f.reauthorization(t, initial.Authorization.Lease, id, 3*time.Minute)
	binding, err := f.sessions.Lookup(t.Context(), request.RuntimeSessionID)
	must(t, err)
	entered := make(chan struct{})
	work, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- f.owner.ReauthorizeProduct(work, id, executionlifecycle.ProductReauthorizationRequest{RequestID: request.RequestID, Lease: request.Authorization.Lease, Fingerprint: strings.Repeat("f", 64), Binding: binding, Load: func(ctx context.Context, _ []json.RawMessage) (*productworkflow.Loaded, *runner.Runner, error) {
			close(entered)
			<-ctx.Done()
			return nil, nil, ctx.Err()
		}}, f.verifier, f.repo)
	}()
	waitSignal(t, entered)
	other := request
	other.RequestID = uuid.NewString()
	_, err = f.service.Reauthorize(t.Context(), id, other)
	if !errors.Is(err, xerror.ErrProductSessionBusy) {
		t.Fatal("contender not busy", err)
	}
	if _, err = f.sessions.Lookup(t.Context(), request.RuntimeSessionID); err != nil {
		t.Fatal("contender retired owner's key", err)
	}
	cancel()
	if err = <-done; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	_, err = f.service.Reauthorize(t.Context(), id, request)
	mustTransition(t, err)
	f.wait(t, id, constants.ExecutionSucceeded)
}
