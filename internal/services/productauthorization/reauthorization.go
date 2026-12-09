package productauthorization

import (
	"context"

	"github.com/A2MaTex/a2matex-runtime/internal/validation/executionlease"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
	xerror "github.com/A2MaTex/a2matex-runtime/pkg/x-error"
)

// Reauthorization belongs to one expired controller revision, never another owner.
type Reauthorization struct {
	current, grant *executionlease.Verified
	state          Snapshot
}

func (r *Reauthorization) Grant() *executionlease.Verified { return r.grant }

func (c *Controller) expiredLocked(ctx context.Context) (Snapshot, error) {
	if err := ctx.Err(); err != nil {
		return c.state, err
	}
	now, err := c.nowLocked()
	if err != nil {
		return c.state, err
	}
	c.advanceLocked(now)
	if c.state.Phase != constants.ProductAuthorizationExpired || c.grant == nil {
		return c.state, xerror.ErrExecutionControlState
	}
	return c.state, nil
}

func (c *Controller) PrepareReauthorization(ctx context.Context, v *executionlease.Verifier, compact string, expected executionlease.Expected, revision uint64) (*Reauthorization, error) {
	c.mu.Lock()
	state, err := c.expiredLocked(ctx)
	current := c.grant
	c.mu.Unlock()
	if err != nil {
		return nil, err
	}
	if revision != state.Revision {
		return nil, xerror.ErrProductSessionUnavailable
	}
	if v == nil {
		return nil, configuration("reauthorize_product_execution", "verifier_missing")
	}
	result, err := v.Verify(ctx, executionlease.Request{Compact: compact, Mode: constants.LeaseVerificationReauthorize, Current: current, Expected: expected})
	if err != nil {
		return nil, err
	}
	return &Reauthorization{current: current, grant: result.Grant, state: state}, nil
}

func (c *Controller) CheckReauthorization(ctx context.Context, r *Reauthorization) (Snapshot, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.checkReauthorizationLocked(ctx, r)
}

func (c *Controller) checkReauthorizationLocked(ctx context.Context, r *Reauthorization) (Snapshot, error) {
	state, err := c.expiredLocked(ctx)
	if err != nil {
		return state, err
	}
	if r == nil || r.current != c.grant || r.state != state {
		return state, xerror.ErrExecutionStaleState
	}
	if !c.lastNow.Before(r.grant.ExpiresAt()) {
		return state, xerror.ErrProductAuthorizationExpired
	}
	return state, nil
}

func (c *Controller) InstallReauthorization(ctx context.Context, r *Reauthorization) (Snapshot, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	state, err := c.checkReauthorizationLocked(ctx, r)
	if err != nil {
		return state, err
	}
	c.grant = r.grant
	c.state.RuntimeSessionID = r.grant.Claims().RuntimeSessionID
	c.state.Sequence = r.grant.Claims().Sequence
	c.state.RefreshAt, c.state.ExpiresAt = r.grant.RefreshAt(), r.grant.ExpiresAt()
	c.state.Phase, c.state.RenewalReason = constants.ProductAuthorizationActive, ""
	c.state.BudgetBlocked, c.budgetPaused = false, false
	c.transitionLocked()
	c.advanceLocked(c.lastNow)
	return c.state, nil
}
