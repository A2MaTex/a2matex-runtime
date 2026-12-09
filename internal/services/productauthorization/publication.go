package productauthorization

import (
	"context"
	"errors"
	"time"

	"github.com/A2MaTex/a2matex-runtime/internal/execution"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
	xerror "github.com/A2MaTex/a2matex-runtime/pkg/x-error"
)

// Publication is a monitor-owned immutable hint, fenced again by the live owner.
type Publication struct{ Snapshot Snapshot }
type AuthorizationPublisher interface {
	PublishAuthorization(context.Context, Publication) (execution.ProductPublicationAck, error)
}

func (c *Controller) publish(ctx context.Context, state Snapshot) error {
	publisher, ok := c.writer.(AuthorizationPublisher)
	if !ok {
		return nil
	} // Standalone gate adapters need not own persistence.
	if c.published.Sequence == state.Sequence && c.published.Phase == state.Phase {
		return nil
	}
	deadline := time.Now().Add(constants.CheckpointTimeout)
	if state.Phase == constants.ProductAuthorizationRenewalRequired && state.ExpiresAt.Before(deadline) {
		deadline = state.ExpiresAt
	}
	work, cancel := context.WithDeadline(ctx, deadline)
	joined, watchDone := make(chan struct{}), make(chan struct{})
	stop := context.AfterFunc(work, func() {
		defer close(watchDone)
		if ctx.Err() == nil && errors.Is(work.Err(), context.DeadlineExceeded) {
			if !time.Now().Before(state.ExpiresAt) {
				c.awaitBudgetJoin(ctx, joined)
			} else {
				c.fail(xerror.WithOperation("publish_product_authorization", context.DeadlineExceeded))
			}
		}
	})
	ack, err := publisher.PublishAuthorization(work, Publication{state})
	close(joined)
	if !stop() {
		<-watchDone
	}
	cancel()
	if err != nil {
		latest := c.Snapshot()
		if errors.Is(err, xerror.ErrProductAuthorizationSuperseded) || latest.Sequence > state.Sequence || latest.Phase == constants.ProductAuthorizationEnded {
			return xerror.ErrProductAuthorizationSuperseded
		}
		if state.Phase == constants.ProductAuthorizationRenewalRequired && !time.Now().Before(state.ExpiresAt) {
			return xerror.ErrProductAuthorizationSuperseded
		}
		return xerror.WithOperation("publish_product_authorization", err)
	}
	p := ack.Provenance
	if ack.Disposition == constants.ProductPublicationSuperseded {
		latest := c.Snapshot()
		changedSessionInvalid := p.RuntimeSessionID != state.RuntimeSessionID &&
			(p.Sequence <= state.Sequence || p.RuntimeSessionID != latest.RuntimeSessionID || p.Sequence != latest.Sequence ||
				!p.RefreshAfter.Equal(latest.RefreshAt) || !p.ExpiresAt.Equal(latest.ExpiresAt))
		if !execution.ValidAuthorizationProjection(p) || p.LeaseFamilyID != state.LeaseFamilyID || changedSessionInvalid ||
			(p.Sequence <= state.Sequence && p.AuthorizationState != string(constants.ProductAuthorizationEnded)) {
			return configuration("publish_product_authorization", "superseded_acknowledgement_invalid")
		}
		if p.AuthorizationState == string(constants.ProductAuthorizationEnded) {
			c.End()
		}
		return xerror.ErrProductAuthorizationSuperseded
	}
	if ack.Disposition != constants.ProductPublicationCommitted && ack.Disposition != constants.ProductPublicationAlreadyTarget ||
		p.RuntimeSessionID != state.RuntimeSessionID || p.LeaseFamilyID != state.LeaseFamilyID || p.Sequence != state.Sequence ||
		!p.RefreshAfter.Equal(state.RefreshAt) || !p.ExpiresAt.Equal(state.ExpiresAt) || p.AuthorizationState != string(state.Phase) || !execution.ValidAuthorizationProjection(p) {
		return configuration("publish_product_authorization", "acknowledgement_invalid")
	}
	c.published = state
	return nil
}
