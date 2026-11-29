package productauthorization

import (
	"context"

	"github.com/A2MaTex/a2matex-runtime/internal/validation/executionlease"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
	xerror "github.com/A2MaTex/a2matex-runtime/pkg/x-error"
)

// GrantFence separates definition identity from the authorization that scheduled a callback.
type GrantFence struct {
	ExecutionID string
	Generation  uint64
	Sequence    int64
}

func (s Snapshot) Fence() GrantFence { return GrantFence{s.ExecutionID, s.Generation, s.Sequence} }

// Renewal can only be prepared from this controller's current opaque verified grant.
type Renewal struct {
	current, grant *executionlease.Verified
	fence          GrantFence
	replayed       bool
}

func (r *Renewal) Grant() *executionlease.Verified { return r.grant }
func (r *Renewal) Fence() GrantFence               { return r.fence }
func (r *Renewal) Replayed() bool                  { return r.replayed }

func (c *Controller) PrepareRenewal(ctx context.Context, v *executionlease.Verifier, compact, session string) (*Renewal, error) {
	if v == nil {
		return nil, configuration("renew_product_authorization", "verifier_missing")
	}
	c.mu.Lock()
	state, err := c.renewableLocked(ctx)
	current := c.grant
	c.mu.Unlock()
	if err != nil {
		return nil, err
	}
	if session != state.RuntimeSessionID {
		return nil, xerror.ErrExecutionLeaseInvalid
	}
	claims := current.Claims()
	result, err := v.Verify(ctx, executionlease.Request{Compact: compact, Mode: constants.LeaseVerificationRenew, Current: current,
		Expected: executionlease.Expected{ExecutionID: claims.ExecutionID, ProductID: claims.ProductID, ReleaseID: claims.ReleaseID, PackageHash: claims.PackageHash, RuntimeSessionID: claims.RuntimeSessionID, RuntimeKeyThumbprint: claims.RuntimeKeyThumbprint}})
	if err != nil {
		return nil, err
	}
	return &Renewal{current: current, grant: result.Grant, fence: state.Fence(), replayed: result.Replayed}, nil
}

func (c *Controller) CheckRenewal(ctx context.Context, r *Renewal) (Snapshot, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	state, err := c.renewableLocked(ctx)
	if err != nil {
		return state, err
	}
	if r == nil || r.current != c.grant || r.fence != state.Fence() {
		return state, xerror.ErrExecutionStaleState
	}
	return state, nil
}

func (c *Controller) InstallRenewal(ctx context.Context, r *Renewal) (Snapshot, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	// A normal stop/terminal authority after the durable commit must never be revived.
	if c.state.Phase == constants.ProductAuthorizationEnded {
		return c.state, nil
	}
	state, err := c.renewableLocked(ctx)
	if err != nil {
		return state, err
	}
	if r == nil || r.current != c.grant || r.fence != state.Fence() {
		return state, xerror.ErrExecutionStaleState
	}
	if r.replayed {
		return state, nil
	}
	c.grant = r.grant
	claims := r.grant.Claims()
	c.state.Sequence = claims.Sequence
	c.state.RefreshAt, c.state.ExpiresAt = r.grant.RefreshAt(), r.grant.ExpiresAt()
	c.state.Phase = constants.ProductAuthorizationActive
	c.state.RenewalReason = ""
	c.state.BudgetBlocked = false
	c.budgetPaused = false
	c.transitionLocked()
	c.advanceLocked(c.lastNow)
	return c.state, nil
}

func (c *Controller) renewableLocked(ctx context.Context) (Snapshot, error) {
	if err := ctx.Err(); err != nil {
		return c.state, err
	}
	now, err := c.nowLocked()
	if err != nil {
		return c.state, err
	}
	c.advanceLocked(now)
	switch c.state.Phase {
	case constants.ProductAuthorizationEnded:
		return c.state, xerror.ErrExecutionControlState
	case constants.ProductAuthorizationExpiring, constants.ProductAuthorizationExpired:
		return c.state, xerror.ErrProductAuthorizationExpired
	}
	if c.grant == nil {
		return c.state, configuration("renew_product_authorization", "grant_missing")
	}
	return c.state, nil
}

func (c *Controller) MatchFence(ctx context.Context, f GrantFence, mode constants.ProductQuiesceMode) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.currentLocked(ctx, ctx, Snapshot{ExecutionID: f.ExecutionID, Generation: f.Generation, Sequence: f.Sequence}, mode)
}
