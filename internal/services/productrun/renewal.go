package productrun

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"

	"github.com/A2MaTex/a2matex-runtime/internal/execution"
	"github.com/A2MaTex/a2matex-runtime/internal/services/executionlifecycle"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
	xerror "github.com/A2MaTex/a2matex-runtime/pkg/x-error"
)

type RenewalAuthorization struct {
	Lease      string `json:"lease"`
	ServerTime string `json:"serverTime"`
}
type RenewalRequest struct {
	RequestID        string               `json:"requestId"`
	RuntimeSessionID string               `json:"runtimeSessionId"`
	Authorization    RenewalAuthorization `json:"authorization"`
}

func ValidRenewal(r RenewalRequest) bool {
	if !execution.ValidID(r.RequestID) || !execution.ValidID(r.RuntimeSessionID) || r.Authorization.Lease == "" || len(r.Authorization.Lease) > constants.ExecutionLeaseMaxBytes {
		return false
	}
	_, err := time.Parse(constants.ExecutionTimestampLayout, r.Authorization.ServerTime)
	return err == nil
}
func renewalFingerprint(id string, r RenewalRequest) string {
	digest := sha256.Sum256([]byte(r.Authorization.Lease))
	raw, _ := json.Marshal([4]string{constants.ProductMutationRenew, id, r.RuntimeSessionID, hex.EncodeToString(digest[:])})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}
func (s *Service) Renew(ctx context.Context, id string, r RenewalRequest) (AuthorizationView, error) {
	if !execution.ValidID(id) || !ValidRenewal(r) {
		return AuthorizationView{}, xerror.ErrProductSessionInvalid
	}
	state, err := s.repository.ProductAuthorizationState(ctx, id)
	if err != nil {
		return AuthorizationView{}, err
	}
	fingerprint := renewalFingerprint(id, r)
	receipt, found, err := s.repository.ProductMutationByRequest(ctx, r.RequestID)
	if err != nil {
		return AuthorizationView{}, err
	}
	if found {
		p := state.Provenance
		if receipt.Operation != constants.ProductMutationRenew || receipt.RunGroupID != id || receipt.RuntimeSessionID != r.RuntimeSessionID || receipt.Fingerprint != fingerprint || receipt.Sequence != p.Sequence || receipt.LeaseFamilyID != p.LeaseFamilyID || receipt.RuntimeSessionID != p.RuntimeSessionID {
			return AuthorizationView{}, xerror.ErrProductRunConflict
		}
		return s.authorizationView(ctx, id, state)
	}
	if state.Status != constants.ExecutionRunning && state.Status != constants.ExecutionPaused {
		return AuthorizationView{}, xerror.ErrExecutionControlState
	}
	if s.verifier == nil {
		return AuthorizationView{}, xerror.ErrProductRunUnavailable
	}
	if err := s.owner.RenewProduct(ctx, id, executionlifecycle.ProductRenewalRequest{RequestID: r.RequestID, RuntimeSessionID: r.RuntimeSessionID, Lease: r.Authorization.Lease, Fingerprint: fingerprint}, s.verifier, s.repository); err != nil {
		if errors.Is(err, xerror.ErrExecutionControlState) {
			if _, liveErr := s.owner.ProductAuthorization(ctx, id); errors.Is(liveErr, xerror.ErrExecutionNotFound) {
				latest, readErr := s.repository.ProductAuthorizationState(ctx, id)
				if readErr != nil {
					return AuthorizationView{}, readErr
				}
				if latest.Status == constants.ExecutionRunning || latest.Status == constants.ExecutionPaused {
					return AuthorizationView{}, xerror.ErrRecoveryIntegrity
				}
			}
		}
		return AuthorizationView{}, err
	}
	state, err = s.repository.ProductAuthorizationState(ctx, id)
	if err != nil {
		return AuthorizationView{}, err
	}
	return s.authorizationView(ctx, id, state)
}
func (s *Service) authorizationView(ctx context.Context, id string, state execution.ProductAuthorizationState) (AuthorizationView, error) {
	p := state.Provenance
	if !execution.ValidProductProvenance(&p) {
		return AuthorizationView{}, xerror.ErrRecoveryIntegrity
	}
	view := AuthorizationView{ExecutionID: id, State: string(constants.ProductAuthorizationEnded), RuntimeSessionID: p.RuntimeSessionID, LeaseFamilyID: p.LeaseFamilyID, Sequence: p.Sequence, RefreshAfter: publicStamp(p.RefreshAfter), ExpiresAt: publicStamp(p.ExpiresAt)}
	if state.Status != constants.ExecutionRunning && state.Status != constants.ExecutionPaused {
		return view, nil
	}
	auth, err := s.owner.ProductAuthorization(ctx, id)
	if errors.Is(err, xerror.ErrExecutionNotFound) {
		again, readErr := s.repository.ProductAuthorizationState(ctx, id)
		if readErr != nil {
			return AuthorizationView{}, readErr
		}
		if again.Status != constants.ExecutionRunning && again.Status != constants.ExecutionPaused {
			return s.authorizationView(ctx, id, again)
		}
		return AuthorizationView{}, xerror.ErrRecoveryIntegrity
	}
	if err != nil {
		return AuthorizationView{}, err
	}
	if auth.ExecutionID != id || auth.RuntimeSessionID != p.RuntimeSessionID || auth.LeaseFamilyID != p.LeaseFamilyID {
		return AuthorizationView{}, xerror.ErrRecoveryIntegrity
	}
	if auth.Phase == constants.ProductAuthorizationEnded {
		return view, nil
	}
	if auth.Sequence != p.Sequence || !auth.RefreshAt.Equal(p.RefreshAfter) || !auth.ExpiresAt.Equal(p.ExpiresAt) || auth.Phase == constants.ProductAuthorizationExpiring {
		return AuthorizationView{}, xerror.ErrProductRunUnavailable
	}
	view.State = string(auth.Phase)
	return view, nil
}
