package repositories

import (
	"context"
	"github.com/A2MaTex/a2matex-runtime/internal/execution"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
)

func (tx Tx) ReadProductAuthorization(ctx context.Context, id string) (*execution.ProductAuthorizationState, error) {
	kind, err := executionKind(ctx, tx, id)
	if err != nil {
		return nil, err
	}
	if kind == constants.ExecutionKindDevelopment {
		return nil, nil
	}
	p, err := readProduct(ctx, tx, id)
	if err != nil {
		return nil, err
	}
	state := &execution.ProductAuthorizationState{Provenance: *p}
	if err := tx.QueryRowContext(ctx, "SELECT status FROM run_groups WHERE id=?", id).Scan(&state.Status); err != nil {
		return nil, storageError(ctx, "read_product_authorization_status", err)
	}
	return state, nil
}

func (tx Tx) UpdateProductAuthorization(ctx context.Context, id string, expected execution.ProductProvenance, state, reason string) error {
	return tx.updateExpected(ctx, "update_product_authorization_projection", `UPDATE product_run_provenance SET authorization_state=?,renewal_reason=?
WHERE run_group_id=? AND runtime_session_id=? AND lease_family_id=? AND lease_sequence=? AND authorization_state=? AND renewal_reason IS ?`,
		state, nullableID(reason), id, expected.RuntimeSessionID, expected.LeaseFamilyID, expected.Sequence, expected.AuthorizationState, nullableID(expected.RenewalReason))
}
