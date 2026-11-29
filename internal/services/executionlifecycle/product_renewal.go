package executionlifecycle

import (
	"context"
	"errors"
	"time"

	"github.com/A2MaTex/a2matex-runtime/internal/execution"
	"github.com/A2MaTex/a2matex-runtime/internal/validation/executionlease"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
	xerror "github.com/A2MaTex/a2matex-runtime/pkg/x-error"
)

// ProductRenewalRequest is transient intent; it is never persisted or logged.
type ProductRenewalRequest struct {
	RequestID        string `json:"-"`
	RuntimeSessionID string `json:"-"`
	Lease            string `json:"-"`
	Fingerprint      string `json:"-"`
}

// RenewProduct registers before cleanup can join controls. Verification borrows no
// workflow material; checkpointMu serializes durable authorization and control writes.
func (l *Service) RenewProduct(ctx context.Context, id string, request ProductRenewalRequest, v *executionlease.Verifier, store execution.ProductAuthorizationStore) error {
	l.mu.Lock()
	p := l.product
	gate := l.gateError()
	l.mu.Unlock()
	if gate != nil {
		return gate
	}
	if p == nil || p.id != id {
		return xerror.ErrExecutionControlState
	}
	p.mu.Lock()
	if p.ended || p.cancelled || p.ctx.Err() != nil {
		p.mu.Unlock()
		return xerror.ErrExecutionControlState
	}
	if p.renewing {
		p.mu.Unlock()
		return xerror.ErrProductSessionBusy
	}
	p.renewing = true
	p.controls.Add(1)
	p.mu.Unlock()
	defer func() { p.mu.Lock(); p.renewing = false; p.mu.Unlock(); p.controls.Done(); p.signal() }()
	renewal, err := p.controller.PrepareRenewal(ctx, v, request.Lease, request.RuntimeSessionID)
	if err != nil {
		return err
	}
	p.checkpointMu.Lock()
	defer p.checkpointMu.Unlock()
	old, err := p.controller.CheckRenewal(ctx, renewal)
	if err != nil {
		return err
	}
	work, cancel := context.WithDeadline(ctx, minDeadline(time.Now().Add(constants.CheckpointTimeout), old.ExpiresAt))
	joined := make(chan struct{})
	stop := context.AfterFunc(p.ctx, func() { cancel(); close(joined) })
	defer func() {
		if !stop() {
			<-joined
		}
		cancel()
	}()
	saved, err := store.ProductAuthorizationState(work, id)
	if err != nil {
		return err
	}
	current := saved.Provenance
	if current.RuntimeSessionID != old.RuntimeSessionID || current.LeaseFamilyID != old.LeaseFamilyID || current.Sequence != old.Sequence || !current.RefreshAfter.Equal(old.RefreshAt) || !current.ExpiresAt.Equal(old.ExpiresAt) {
		return xerror.ErrRecoveryIntegrity
	}
	identity := p.provenance
	identity.Sequence = current.Sequence
	identity.RefreshAfter = current.RefreshAfter
	identity.ExpiresAt = current.ExpiresAt
	if !current.Equal(identity) {
		return xerror.ErrRecoveryIntegrity
	}
	claims := renewal.Grant().Claims()
	if current.Package.ProductID != claims.ProductID || current.Package.ReleaseID != claims.ReleaseID || current.Package.PackageHash != claims.PackageHash {
		return xerror.ErrRecoveryIntegrity
	}
	next := current
	next.Sequence = claims.Sequence
	next.RefreshAfter = time.Unix(claims.RefreshAfter, 0).UTC()
	next.ExpiresAt = time.Unix(claims.ExpiresAt, 0).UTC()
	receipt := execution.ProductMutation{RequestID: request.RequestID, Operation: constants.ProductMutationRenew, RunGroupID: id, RuntimeSessionID: request.RuntimeSessionID, LeaseFamilyID: claims.LeaseFamilyID, LeaseID: claims.LeaseID, Sequence: claims.Sequence, Fingerprint: request.Fingerprint, CreatedAt: time.Now().UTC()}
	if _, err = p.controller.CheckRenewal(work, renewal); err != nil {
		return err
	}
	ack, err := store.CommitProductRenewal(work, execution.ProductRenewalChange{Expected: current, Candidate: next, Receipt: receipt})
	// Once committed, request cancellation cannot abandon installation. Unknown
	// commits receive one bounded read reconciliation, never a compensating write.
	install, finish := l.cleanupContext(p.ctx)
	defer finish()
	if errors.Is(err, xerror.ErrExecutionCommitUnknown) || err == nil && !ack.Receipt.Matches(receipt) {
		recovered, found, readErr := store.ProductMutationByRequest(install, request.RequestID)
		state, stateErr := store.ProductAuthorizationState(install, id)
		if readErr != nil || stateErr != nil || !found || !recovered.Matches(receipt) || !state.Provenance.Equal(next) {
			fatal := xerror.WithOperation("reconcile_product_renewal", xerror.ErrExecutionCommitUnknown)
			p.Fail(fatal)
			return fatal
		}
		err = nil
	}
	if err != nil {
		return xerror.WithOperation("commit_product_renewal", err)
	}
	if renewal.Replayed() {
		return nil
	}
	state, err := p.controller.InstallRenewal(install, renewal)
	if err != nil {
		// A committed extension cannot be installed after old expiry. Fence the
		// process so safe history is reconciled on reopen without resurrecting work.
		fatal := xerror.WithOperation("install_product_renewal", errors.Join(xerror.ErrExecutionCommitUnknown, err))
		p.Fail(fatal)
		return fatal
	}
	p.mu.Lock()
	if state.Phase != constants.ProductAuthorizationEnded && !p.expiring && !p.cancelled && !p.ended && p.hold {
		p.authorizationResumePending = true
	}
	p.mu.Unlock()
	p.signal()
	return nil
}
func minDeadline(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

// resumeAuthorization runs only in the owner loop after the original epoch has
// joined. Renewing never reopens an old park channel or mutates active continuations.
func (p *ProductGroup) resumeAuthorization() error {
	p.checkpointMu.Lock()
	defer p.checkpointMu.Unlock()
	p.mu.Lock()
	if !p.authorizationResumePending || p.userPause || p.pending != "" || p.expiring || p.cancelled || p.ended || p.ctx.Err() != nil {
		p.mu.Unlock()
		return nil
	}
	p.authorizationResumePending = false
	if p.epochDone != nil {
		select {
		case <-p.epochDone:
		default:
			p.mu.Unlock()
			return xerror.ErrExecutionStaleState
		}
	}
	paused := p.paused
	members := make([]execution.Boundary, 0, len(p.states))
	timeouts := make([]int64, 0, len(p.states))
	for i, s := range p.states {
		if p.terminal[i] {
			continue
		}
		next := s.Result.NextNodeID
		if next == "" {
			next = p.loaded.Document.EntryNodeID
		}
		timeout, ok := p.worker.NodeTimeout(next)
		if !ok {
			p.mu.Unlock()
			return xerror.ErrExecutionLifecycleInvalid
		}
		status := s.Expected
		if paused {
			status = constants.ExecutionPaused
		}
		members = append(members, execution.Boundary{DeviceExecutionID: p.devices[i].DeviceExecutionID, Status: status, NextNodeID: next, Sequence: s.Result.LastAttempt.Sequence, AttemptID: s.Result.LastAttempt.Ref.AttemptID})
		timeouts = append(timeouts, timeout)
	}
	p.mu.Unlock()
	if len(members) == 0 {
		return nil
	}
	work, cancel := p.lifecycle.cleanupContext(p.ctx)
	defer cancel()
	for _, timeout := range timeouts {
		decision, err := p.controller.BeforeAttempt(work, timeout)
		if err != nil {
			return err
		}
		if decision.Kind != constants.ProductAttemptAllow {
			return nil
		}
	}
	if paused {
		result, err := p.lifecycle.checkpoints.ResumeGroup(work, execution.GroupControlRequest{RunGroupID: p.id, Now: time.Now().UTC(), Members: members})
		if err != nil {
			return err
		}
		if result.RunGroupID != p.id || result.Disposition != constants.GroupControlCommitted {
			return xerror.ErrExecutionStaleState
		}
	}
	auth, err := p.controller.Observe(work)
	if err != nil {
		return err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if paused {
		p.paused = false
		for i, s := range p.states {
			if !p.terminal[i] {
				s.Resume()
			}
		}
	}
	if !p.userPause && p.pending == "" && !p.expiring && !p.cancelled && !p.ended && !auth.BudgetBlocked && (auth.Phase == constants.ProductAuthorizationActive || auth.Phase == constants.ProductAuthorizationRenewalRequired) {
		p.hold = false
	}
	return nil
}
