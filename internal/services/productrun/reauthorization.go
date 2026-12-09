package productrun

import (
	"context"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"time"

	"github.com/A2MaTex/a2matex-runtime/internal/execution"
	"github.com/A2MaTex/a2matex-runtime/internal/execution/runner"
	"github.com/A2MaTex/a2matex-runtime/internal/services/executionlifecycle"
	"github.com/A2MaTex/a2matex-runtime/internal/services/productsession"
	"github.com/A2MaTex/a2matex-runtime/internal/services/productworkflow"
	"github.com/A2MaTex/a2matex-runtime/internal/validation/keyenvelope"
	packagevalidation "github.com/A2MaTex/a2matex-runtime/internal/validation/productpackage"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
	xerror "github.com/A2MaTex/a2matex-runtime/pkg/x-error"
)

// ReauthorizationSource avoids a facade -> sessions -> facade dependency cycle.
type ReauthorizationSource struct {
	repository execution.ProductAuthorizationStore
	owner      *executionlifecycle.Service
}

func NewReauthorizationSource(repository execution.ProductAuthorizationStore, owner *executionlifecycle.Service) *ReauthorizationSource {
	return &ReauthorizationSource{repository: repository, owner: owner}
}
func (s *ReauthorizationSource) Resolve(ctx context.Context, id string) (productsession.ReauthorizationTarget, error) {
	saved, err := s.repository.ProductAuthorizationState(ctx, id)
	if err != nil {
		return productsession.ReauthorizationTarget{}, err
	}
	return s.owner.ReauthorizationTarget(ctx, id, saved)
}

type ReauthorizationRequest struct {
	RequestID        string        `json:"requestId"`
	RuntimeSessionID string        `json:"runtimeSessionId"`
	Authorization    Authorization `json:"authorization"`
	Directory        string        `json:"-"`
}

func ValidReauthorization(r ReauthorizationRequest) bool {
	if !execution.ValidID(r.RequestID) || !execution.ValidID(r.RuntimeSessionID) || r.Directory == "" || r.Authorization.Lease == "" || len(r.Authorization.Lease) > constants.ExecutionLeaseMaxBytes {
		return false
	}
	_, err := time.Parse(constants.ExecutionTimestampLayout, r.Authorization.ServerTime)
	return err == nil
}
func reauthorizationFingerprint(ctx context.Context, id string, r ReauthorizationRequest) (string, error) {
	canonical, err := keyenvelope.Canonical(ctx, r.Authorization.KeyEnvelope)
	if err != nil {
		return "", err
	}
	leaseHash, envelopeHash := sha256.Sum256([]byte(r.Authorization.Lease)), sha256.Sum256(canonical)
	clear(canonical)
	raw, err := json.Marshal([6]string{constants.ProductMutationReauthorize, id, r.RuntimeSessionID, RootHash(r.Directory), hex.EncodeToString(leaseHash[:]), hex.EncodeToString(envelopeHash[:])})
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(raw)
	return hex.EncodeToString(digest[:]), nil
}

func (s *Service) Reauthorize(ctx context.Context, id string, r ReauthorizationRequest) (Snapshot, error) {
	if !execution.ValidID(id) || !ValidReauthorization(r) {
		return Snapshot{}, xerror.ErrProductSessionInvalid
	}
	saved, err := s.repository.ProductAuthorizationState(ctx, id)
	if err != nil {
		return Snapshot{}, err
	}
	fingerprint, err := reauthorizationFingerprint(ctx, id, r)
	if err != nil {
		return Snapshot{}, err
	}
	receipt, found, err := s.repository.ProductMutationByRequest(ctx, r.RequestID)
	if err != nil {
		return Snapshot{}, err
	}
	if found {
		p := saved.Provenance
		if receipt.Operation != constants.ProductMutationReauthorize || receipt.RunGroupID != id || receipt.RuntimeSessionID != r.RuntimeSessionID || receipt.Fingerprint != fingerprint || receipt.RuntimeSessionID != p.RuntimeSessionID || receipt.LeaseFamilyID != p.LeaseFamilyID || receipt.Sequence != p.Sequence {
			return Snapshot{}, xerror.ErrProductRunConflict
		}
		return s.ByID(ctx, id)
	}
	if saved.Status != constants.ExecutionPaused {
		return Snapshot{}, xerror.ErrExecutionControlState
	}
	if s.verifier == nil {
		return Snapshot{}, xerror.ErrProductRunUnavailable
	}
	binding, err := s.sessions.Lookup(ctx, r.RuntimeSessionID)
	if err != nil {
		return Snapshot{}, err
	}
	if binding.Purpose != constants.ProductSessionReauthorize || binding.ExecutionID != id {
		return Snapshot{}, xerror.ErrProductSessionUnavailable
	}
	if binding.Location.Directory != r.Directory || binding.RequestID == r.RequestID {
		return Snapshot{}, xerror.ErrProductSessionInvalid
	}
	// A rejected contender must not retire a preparation borrowed by the slot owner.
	// Unconsumed material stays bounded by J5's normal pending lifetime.
	load := func(work context.Context, inputs []json.RawMessage) (*productworkflow.Loaded, *runner.Runner, error) {
		material, err := s.sessions.Consume(work, binding)
		if err != nil {
			return nil, nil, err
		}
		defer material.Close()
		var loaded *productworkflow.Loaded
		err = material.Use(work, func(key *rsa.PrivateKey, capture *packagevalidation.VerifiedPackage) error {
			return keyenvelope.WithContentKey(work, keyenvelope.Request{PrivateKey: key, Envelope: r.Authorization.KeyEnvelope, Expected: keyenvelope.Expected{ReleaseID: binding.Package.ReleaseID, RuntimeSessionID: binding.RuntimeSessionID, RuntimeKeyThumbprint: binding.RuntimeKeyThumbprint}}, func(ctx context.Context, key []byte) error {
				var err error
				loaded, err = s.loader.Load(ctx, productworkflow.Request{Package: capture, Expected: binding.Package, ContentKey: key, DeviceInputs: inputs})
				return err
			})
		})
		if err != nil {
			return loaded, nil, err
		}
		worker, err := s.admission.CheckedRunner(work, loaded)
		return loaded, worker, err
	}
	err = s.owner.ReauthorizeProduct(ctx, id, executionlifecycle.ProductReauthorizationRequest{RequestID: r.RequestID, Lease: r.Authorization.Lease, Fingerprint: fingerprint, Binding: binding, Load: load}, s.verifier, s.repository)
	if err != nil {
		return Snapshot{}, xerror.WithOperation("reauthorize_product_run", err)
	}
	return s.ByID(ctx, id)
}
