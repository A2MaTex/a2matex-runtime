package executionlifecycle

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/A2MaTex/a2matex-runtime/internal/execution"
	"github.com/A2MaTex/a2matex-runtime/internal/execution/runner"
	"github.com/A2MaTex/a2matex-runtime/internal/services/productauthorization"
	"github.com/A2MaTex/a2matex-runtime/internal/services/productsession"
	"github.com/A2MaTex/a2matex-runtime/internal/services/productworkflow"
	"github.com/A2MaTex/a2matex-runtime/internal/validation/executionlease"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
	xerror "github.com/A2MaTex/a2matex-runtime/pkg/x-error"
)

// ProductReauthorizationRequest carries only transient intent and an owned loader.
// Load borrows copied inputs; its returned definition transfers only after commit.
type ProductReauthorizationRequest struct {
	RequestID, Lease, Fingerprint string
	Binding                       productsession.Binding
	Load                          func(context.Context, []json.RawMessage) (*productworkflow.Loaded, *runner.Runner, error)
}

func (l *Service) reauthorizationOwner(id string) (*ProductGroup, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := l.gateError(); err != nil {
		return nil, err
	}
	if l.product == nil || l.product.id != id {
		return nil, xerror.ErrExecutionControlState
	}
	return l.product, nil
}

// ReauthorizationTarget checks saved metadata against the live parked owner without I/O under its locks.
func (l *Service) ReauthorizationTarget(ctx context.Context, id string, saved execution.ProductAuthorizationState) (productsession.ReauthorizationTarget, error) {
	p, err := l.reauthorizationOwner(id)
	if err != nil {
		return productsession.ReauthorizationTarget{}, err
	}
	p.checkpointMu.Lock()
	defer p.checkpointMu.Unlock()
	state, err := p.controller.Observe(ctx)
	if err != nil {
		return productsession.ReauthorizationTarget{}, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.expiredTargetLocked(state, saved); err != nil {
		return productsession.ReauthorizationTarget{}, err
	}
	return productsession.ReauthorizationTarget{ExecutionID: id, PreviousLeaseFamilyID: state.LeaseFamilyID, Package: p.provenance.Package, RuntimeIRHash: p.provenance.RuntimeIRHash, Revision: state.Revision}, nil
}

// Caller holds p.mu; all continuation borrowers have joined before a target is eligible.
func (p *ProductGroup) expiredTargetLocked(state productauthorization.Snapshot, saved execution.ProductAuthorizationState) error {
	if p.ended || p.cancelled || p.ctx.Err() != nil || p.failure != nil {
		return xerror.ErrExecutionControlState
	}
	if state.Phase != constants.ProductAuthorizationExpired {
		return xerror.ErrExecutionControlState
	}
	if !p.paused || !p.expiring || !p.hold || p.loaded != nil || p.worker != nil || p.pending != "" {
		return xerror.ErrProductSessionBusy
	}
	if p.epochDone != nil {
		select {
		case <-p.epochDone:
		default:
			return xerror.ErrProductSessionBusy
		}
	}
	identity := p.provenance
	identity.RuntimeSessionID = state.RuntimeSessionID
	identity.Sequence, identity.RefreshAfter, identity.ExpiresAt = state.Sequence, state.RefreshAt, state.ExpiresAt
	if saved.Status != constants.ExecutionPaused || saved.Provenance.AuthorizationState != string(constants.ProductAuthorizationExpired) || !saved.Provenance.Equal(identity) {
		return xerror.ErrProductRunUnavailable
	}
	unfinished := false
	for i, s := range p.states {
		if p.terminal[i] {
			continue
		}
		unfinished = true
		if s.Result.NextNodeID == "" || s.Result.LastAttempt.Began && !s.Result.LastAttempt.Finished {
			return xerror.ErrExecutionStaleState
		}
	}
	if !unfinished {
		return xerror.ErrExecutionControlState
	}
	return nil
}

func (l *Service) ReauthorizeProduct(ctx context.Context, id string, r ProductReauthorizationRequest, verifier *executionlease.Verifier, store execution.ProductReauthorizationStore) error {
	p, err := l.reauthorizationOwner(id)
	if err != nil {
		return err
	}
	if r.Load == nil || r.Binding.ExecutionID != id || r.Binding.Purpose != constants.ProductSessionReauthorize {
		return xerror.ErrProductSessionUnavailable
	}
	p.mu.Lock()
	if p.ended || p.cancelled || p.ctx.Err() != nil {
		p.mu.Unlock()
		return xerror.ErrExecutionControlState
	}
	if p.renewing || p.pending != "" {
		p.mu.Unlock()
		return xerror.ErrProductSessionBusy
	}
	p.renewing = true
	p.controls.Add(1)
	p.mu.Unlock()
	defer func() { p.mu.Lock(); p.renewing = false; p.mu.Unlock(); p.controls.Done(); p.signal() }()

	// The operation is registered before borrowing any continuation or key material.
	work, cancel := context.WithCancel(ctx)
	joined := make(chan struct{})
	stop := context.AfterFunc(p.ctx, func() { cancel(); close(joined) })
	defer func() {
		if !stop() {
			<-joined
		}
		cancel()
	}()
	binding := r.Binding
	expected := executionlease.Expected{ExecutionID: id, ProductID: binding.Package.ProductID, ReleaseID: binding.Package.ReleaseID, PackageHash: binding.Package.PackageHash, RuntimeSessionID: binding.RuntimeSessionID, RuntimeKeyThumbprint: binding.RuntimeKeyThumbprint}
	candidate, err := p.controller.PrepareReauthorization(work, verifier, r.Lease, expected, binding.TargetRevision)
	if err != nil {
		return err
	}
	work, deadlineCancel := context.WithDeadline(work, minDeadline(time.Now().Add(constants.CheckpointTimeout), candidate.Grant().ExpiresAt()))
	defer deadlineCancel()
	saved, err := store.ProductAuthorizationState(work, id)
	if err != nil {
		return err
	}
	target, err := l.ReauthorizationTarget(work, id, saved)
	if err != nil {
		return err
	}
	if target.Revision != binding.TargetRevision || target.Package != binding.Package || target.RuntimeIRHash != binding.RuntimeIRHash || target.PreviousLeaseFamilyID != binding.PreviousLeaseFamilyID {
		return xerror.ErrProductSessionUnavailable
	}
	p.mu.Lock()
	inputs := make([]json.RawMessage, 0, len(p.states))
	for i, s := range p.states {
		if p.terminal[i] {
			continue
		}
		raw, err := json.Marshal(s.Values.WorkflowInputs)
		if err != nil {
			p.mu.Unlock()
			clearReauthorizationInputs(inputs)
			return xerror.ErrExecutionLifecycleInvalid
		}
		inputs = append(inputs, raw)
	}
	p.mu.Unlock()
	defer clearReauthorizationInputs(inputs)
	loaded, worker, err := r.Load(work, inputs)
	transferred := false
	defer func() {
		if !transferred {
			loaded.Close()
		}
	}()
	if err != nil {
		return err
	}
	if loaded == nil || loaded.Document == nil || worker == nil || loaded.RuntimeIRHash != binding.RuntimeIRHash {
		return xerror.ErrProductPackageInvalid
	}
	// Discard loader validation copies. Existing continuations keep their original input ownership.
	for _, values := range loaded.TakeInputs() {
		for _, raw := range values {
			clear(raw)
		}
		clear(values)
	}
	p.checkpointMu.Lock()
	defer p.checkpointMu.Unlock()
	old, err := p.controller.CheckReauthorization(work, candidate)
	if err != nil {
		return err
	}
	p.mu.Lock()
	err = p.expiredTargetLocked(old, saved)
	if err == nil {
		for i, s := range p.states {
			if !p.terminal[i] {
				if _, ok := worker.NodeTimeout(s.Result.NextNodeID); !ok {
					err = xerror.ErrExecutionLifecycleInvalid
					break
				}
			}
		}
	}
	p.mu.Unlock()
	if err != nil {
		if errors.Is(err, xerror.ErrExecutionLifecycleInvalid) {
			p.Fail(err)
		}
		return err
	}
	next := saved.Provenance
	claims := candidate.Grant().Claims()
	next.RuntimeSessionID, next.Sequence = claims.RuntimeSessionID, claims.Sequence
	next.RefreshAfter, next.ExpiresAt = candidate.Grant().RefreshAt(), candidate.Grant().ExpiresAt()
	next.AuthorizationState, next.RenewalReason = string(constants.ProductAuthorizationActive), ""
	receipt := execution.ProductMutation{RequestID: r.RequestID, Operation: constants.ProductMutationReauthorize, RunGroupID: id, RuntimeSessionID: binding.RuntimeSessionID, LeaseFamilyID: claims.LeaseFamilyID, LeaseID: claims.LeaseID, Sequence: claims.Sequence, Fingerprint: r.Fingerprint, CreatedAt: time.Now().UTC()}
	ack, err := store.CommitProductReauthorization(work, execution.ProductRenewalChange{Expected: saved.Provenance, Candidate: next, Receipt: receipt})
	install, finish := l.cleanupContext(p.ctx)
	defer finish()
	if errors.Is(err, xerror.ErrExecutionCommitUnknown) || err == nil && (!ack.Receipt.Matches(receipt) || ack.Replayed) {
		actual, found, readErr := store.ProductMutationByRequest(install, r.RequestID)
		state, stateErr := store.ProductAuthorizationState(install, id)
		if readErr != nil || stateErr != nil || !found || !actual.Matches(receipt) || !state.Provenance.Equal(next) || state.Provenance.AuthorizationState != next.AuthorizationState {
			fatal := xerror.WithOperation("reconcile_product_reauthorization", xerror.ErrExecutionCommitUnknown)
			p.Fail(fatal)
			return fatal
		}
		err = nil
	}
	if err != nil {
		return xerror.WithOperation("commit_product_reauthorization", err)
	}
	// Stop can win after commit. Preserve history while leaving the owner fenced.
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.cancelled || p.ended || p.ctx.Err() != nil {
		return xerror.ErrProductRunUnavailable
	}
	if _, err := p.controller.InstallReauthorization(install, candidate); err != nil {
		fatal := xerror.WithOperation("install_product_reauthorization", errors.Join(xerror.ErrExecutionCommitUnknown, err))
		p.Fail(fatal)
		return fatal
	}
	p.provenance, p.loaded, p.worker = next, loaded, worker
	p.expiring = false
	p.authorizationResumePending = true
	transferred = true
	p.signal()
	return nil
}

func clearReauthorizationInputs(inputs []json.RawMessage) {
	for _, raw := range inputs {
		clear(raw)
	}
	clear(inputs)
}
