package executionlifecycle

import (
	"context"
	"time"

	"github.com/A2MaTex/a2matex-runtime/internal/execution"
	"github.com/A2MaTex/a2matex-runtime/internal/services/productauthorization"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
	xerror "github.com/A2MaTex/a2matex-runtime/pkg/x-error"
)

func (p *ProductGroup) PublishAuthorization(ctx context.Context, r productauthorization.Publication) (execution.ProductPublicationAck, error) {
	p.checkpointMu.Lock()
	defer p.checkpointMu.Unlock()
	current, err := p.controller.Observe(ctx)
	if err != nil {
		return execution.ProductPublicationAck{}, err
	}
	if current.Sequence != r.Snapshot.Sequence || current.Phase == constants.ProductAuthorizationEnded ||
		(r.Snapshot.Phase == constants.ProductAuthorizationRenewalRequired && current.Phase != constants.ProductAuthorizationRenewalRequired) {
		return execution.ProductPublicationAck{}, xerror.ErrProductAuthorizationSuperseded
	}
	if current.Generation != r.Snapshot.Generation || current.ExecutionID != p.id || current.ExecutionID != r.Snapshot.ExecutionID ||
		current.RuntimeSessionID != r.Snapshot.RuntimeSessionID || current.LeaseFamilyID != r.Snapshot.LeaseFamilyID ||
		!current.RefreshAt.Equal(r.Snapshot.RefreshAt) || !current.ExpiresAt.Equal(r.Snapshot.ExpiresAt) ||
		(r.Snapshot.Phase == constants.ProductAuthorizationExpired && current.Phase != constants.ProductAuthorizationExpired) {
		return execution.ProductPublicationAck{}, xerror.ErrRecoveryIntegrity
	}
	expected := p.provenance
	expected.Sequence, expected.RefreshAfter, expected.ExpiresAt = current.Sequence, current.RefreshAt, current.ExpiresAt
	reason := ""
	if current.Phase == constants.ProductAuthorizationRenewalRequired {
		reason = string(current.RenewalReason)
	}
	return p.lifecycle.checkpoints.PublishProductAuthorization(ctx, execution.ProductPublication{RunGroupID: p.id, Expected: expected, State: string(current.Phase), Reason: reason, Now: time.Now().UTC()})
}
