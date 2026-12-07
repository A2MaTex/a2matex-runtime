package services

import (
	"context"
	"errors"
	"time"

	"github.com/A2MaTex/a2matex-runtime/internal/execution"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
	xerror "github.com/A2MaTex/a2matex-runtime/pkg/x-error"
)

// endProductAuthorization joins the existing terminal transaction, never a cleanup write.
func endProductAuthorization(ctx context.Context, tx execution.ProductAuthorizationTx, id string, now time.Time, legacy bool) (*execution.PendingEvent, error) {
	state, err := tx.ReadProductAuthorization(ctx, id)
	if err != nil || state == nil {
		return nil, err
	}
	p := state.Provenance
	if p.AuthorizationState == string(constants.ProductAuthorizationEnded) && !legacy {
		return nil, nil
	}
	if state.Status == constants.ExecutionRunning || state.Status == constants.ExecutionPaused {
		return nil, xerror.ErrRecoveryIntegrity
	}
	if err := tx.UpdateProductAuthorization(ctx, id, p, string(constants.ProductAuthorizationEnded), ""); err != nil {
		return nil, err
	}
	p.AuthorizationState, p.RenewalReason = string(constants.ProductAuthorizationEnded), ""
	event, err := execution.ProductAuthorizationEvent(id, p, now)
	return &event, err
}

// PublishProductAuthorization serializes one bounded monitor transition with checkpoints.
func (s *CheckpointService) PublishProductAuthorization(ctx context.Context, r execution.ProductPublication) (execution.ProductPublicationAck, error) {
	if !execution.ValidID(r.RunGroupID) || !execution.ValidProductProvenance(&r.Expected) || r.Now.IsZero() ||
		(r.State != string(constants.ProductAuthorizationRenewalRequired) && r.State != string(constants.ProductAuthorizationExpired)) {
		return execution.ProductPublicationAck{}, xerror.ErrExecutionInvalidInput
	}
	target := r.Expected
	target.AuthorizationState, target.RenewalReason = r.State, r.Reason
	if !execution.ValidAuthorizationProjection(target) {
		return execution.ProductPublicationAck{}, xerror.ErrExecutionInvalidInput
	}
	ctx, cancel := context.WithTimeout(ctx, constants.CheckpointTimeout)
	defer cancel()
	if err := s.lockWriter(ctx, false); err != nil {
		return execution.ProductPublicationAck{}, err
	}
	defer func() { <-s.gate }()
	var ack execution.ProductPublicationAck
	err := s.repository.WithCheckpointTx(ctx, func(tx execution.CheckpointTx) error {
		state, err := tx.ReadProductAuthorization(ctx, r.RunGroupID)
		if err != nil {
			return err
		}
		if state == nil {
			return xerror.ErrRecoveryIntegrity
		}
		p := state.Provenance
		identity := r.Expected
		identity.Sequence, identity.RefreshAfter, identity.ExpiresAt = p.Sequence, p.RefreshAfter, p.ExpiresAt
		if !p.Equal(identity) {
			return xerror.ErrRecoveryIntegrity
		}
		ack = execution.ProductPublicationAck{Provenance: p, Disposition: constants.ProductPublicationSuperseded}
		if p.Sequence > r.Expected.Sequence || state.Status != constants.ExecutionRunning && state.Status != constants.ExecutionPaused {
			return nil
		}
		if !p.Equal(r.Expected) {
			return xerror.ErrRecoveryIntegrity
		}
		if p.AuthorizationState == r.State {
			ack.Disposition = constants.ProductPublicationAlreadyTarget
			return nil
		}
		if p.AuthorizationState == string(constants.ProductAuthorizationExpired) || p.AuthorizationState == string(constants.ProductAuthorizationEnded) {
			return nil
		}
		if err := tx.UpdateProductAuthorization(ctx, r.RunGroupID, p, r.State, r.Reason); err != nil {
			return err
		}
		event, err := execution.ProductAuthorizationEvent(r.RunGroupID, target, r.Now)
		if err != nil {
			return err
		}
		if _, err = tx.AppendEvents(ctx, []execution.PendingEvent{event}); err != nil {
			return err
		}
		ack = execution.ProductPublicationAck{Disposition: constants.ProductPublicationCommitted, Provenance: target}
		return nil
	})
	if errors.Is(err, xerror.ErrExecutionCommitUnknown) {
		reader, ok := s.repository.(interface {
			ProductAuthorizationState(context.Context, string) (execution.ProductAuthorizationState, error)
		})
		if ok {
			state, readErr := reader.ProductAuthorizationState(ctx, r.RunGroupID)
			p := state.Provenance
			if readErr == nil && p.Equal(target) && p.AuthorizationState == r.State && (r.State != string(constants.ProductAuthorizationExpired) || p.RenewalReason == "") {
				s.repository.NotifyRecoveredCheckpoint()
				return execution.ProductPublicationAck{Disposition: constants.ProductPublicationAlreadyTarget, Provenance: p}, nil
			}
			if readErr == nil && (p.Sequence > r.Expected.Sequence || state.Status != constants.ExecutionRunning && state.Status != constants.ExecutionPaused) {
				return execution.ProductPublicationAck{Disposition: constants.ProductPublicationSuperseded, Provenance: p}, nil
			}
		}
	}
	if err != nil {
		if ctx.Err() != nil && !errors.Is(err, xerror.ErrExecutionCommitUnknown) {
			return execution.ProductPublicationAck{}, xerror.WithOperation("publish_product_authorization", err)
		}
		return execution.ProductPublicationAck{}, s.fail(xerror.WithOperation("publish_product_authorization", err))
	}
	return ack, nil
}
