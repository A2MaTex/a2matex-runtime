package execution

import (
	"context"
	"time"

	packagevalidation "github.com/A2MaTex/a2matex-runtime/internal/validation/productpackage"
)

// ProductMutation is safe retry identity, never a copy of its authorization body.
type ProductMutation struct {
	RequestID, Operation, RunGroupID, RuntimeSessionID, LeaseFamilyID, LeaseID, Fingerprint string
	Sequence                                                                                int64
	CreatedAt                                                                               time.Time
}

func (m ProductMutation) Matches(other ProductMutation) bool {
	return m.RequestID == other.RequestID && m.Operation == other.Operation && m.RunGroupID == other.RunGroupID &&
		m.RuntimeSessionID == other.RuntimeSessionID && m.LeaseFamilyID == other.LeaseFamilyID &&
		m.LeaseID == other.LeaseID && m.Sequence == other.Sequence && m.Fingerprint == other.Fingerprint
}

type ProductRenewalChange struct {
	Expected, Candidate ProductProvenance
	Receipt             ProductMutation
}
type ProductRenewalAck struct {
	Receipt  ProductMutation
	Replayed bool
}
type ProductAuthorizationState struct {
	Provenance ProductProvenance
	Status     string
}
type ProductAuthorizationStore interface {
	ProductAuthorizationState(context.Context, string) (ProductAuthorizationState, error)
	ProductMutationByRequest(context.Context, string) (ProductMutation, bool, error)
	CommitProductRenewal(context.Context, ProductRenewalChange) (ProductRenewalAck, error)
}

// ProductReauthorizationStore reuses the mutation journal without changing its schema.
type ProductReauthorizationStore interface {
	ProductAuthorizationStore
	CommitProductReauthorization(context.Context, ProductRenewalChange) (ProductRenewalAck, error)
}

func (p ProductProvenance) Equal(other ProductProvenance) bool {
	if !p.RefreshAfter.Equal(other.RefreshAfter) || !p.ExpiresAt.Equal(other.ExpiresAt) {
		return false
	}
	p.RefreshAfter, p.ExpiresAt = other.RefreshAfter, other.ExpiresAt
	p.AuthorizationState, p.RenewalReason = other.AuthorizationState, other.RenewalReason
	return p == other
}

// ProductProvenance contains safe durable identity, never execution material.
type ProductProvenance struct {
	AuthorizationState string                          `json:"-"`
	RenewalReason      string                          `json:"-"`
	Package            packagevalidation.PublicPackage `json:"-"`
	RuntimeIRHash      string                          `json:"-"`
	RootHash           string                          `json:"-"`
	RuntimeSessionID   string                          `json:"-"`
	LeaseFamilyID      string                          `json:"-"`
	Sequence           int64                           `json:"-"`
	RefreshAfter       time.Time                       `json:"-"`
	ExpiresAt          time.Time                       `json:"-"`
}

// ValidProductProvenance validates service-owned metadata before SQL writes.
func ValidProductProvenance(p *ProductProvenance) bool {
	if p == nil {
		return false
	}
	hash := func(s string) bool {
		if len(s) != 64 {
			return false
		}
		for _, c := range s {
			if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
				return false
			}
		}
		return true
	}
	return ValidID(p.Package.ProductID) && ValidID(p.Package.ReleaseID) && p.Package.Version != "" && hash(p.Package.PackageHash) && hash(p.RuntimeIRHash) && hash(p.RootHash) && ValidID(p.RuntimeSessionID) && ValidID(p.LeaseFamilyID) && p.Sequence > 0 && !p.RefreshAfter.IsZero() && p.ExpiresAt.After(p.RefreshAfter)
}
