package repositories

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/A2MaTex/a2matex-runtime/internal/execution"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
	xerror "github.com/A2MaTex/a2matex-runtime/pkg/x-error"
)

func readProductMutation(ctx context.Context, tx Tx, id string) (execution.ProductMutation, bool, error) {
	var m execution.ProductMutation
	var created int64
	err := tx.QueryRowContext(ctx, `SELECT request_id,operation,run_group_id,runtime_session_id,lease_family_id,lease_id,lease_sequence,request_fingerprint,created_at FROM product_authorization_mutations WHERE request_id=?`, id).Scan(
		&m.RequestID, &m.Operation, &m.RunGroupID, &m.RuntimeSessionID, &m.LeaseFamilyID, &m.LeaseID, &m.Sequence, &m.Fingerprint, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return m, false, nil
	}
	if err != nil {
		return m, false, storageError(ctx, "read_product_mutation", err)
	}
	m.CreatedAt = time.UnixMilli(created).UTC()
	return m, true, nil
}

func (s *ExecutionRepository) ProductMutationByRequest(ctx context.Context, id string) (execution.ProductMutation, bool, error) {
	var m execution.ProductMutation
	var found bool
	err := s.withReadTx(ctx, func(tx Tx) error { var err error; m, found, err = readProductMutation(ctx, tx, id); return err })
	return m, found, err
}

// CommitProductRenewal changes only safe metadata, under the existing single store transaction.
func (s *ExecutionRepository) CommitProductRenewal(ctx context.Context, c execution.ProductRenewalChange) (execution.ProductRenewalAck, error) {
	return s.commitProductMutation(ctx, c, false)
}

func (s *ExecutionRepository) CommitProductReauthorization(ctx context.Context, c execution.ProductRenewalChange) (execution.ProductRenewalAck, error) {
	return s.commitProductMutation(ctx, c, true)
}

func (s *ExecutionRepository) commitProductMutation(ctx context.Context, c execution.ProductRenewalChange, reauthorize bool) (execution.ProductRenewalAck, error) {
	var ack execution.ProductRenewalAck
	err := s.WithWriteTx(ctx, func(tx Tx) error {
		kind, err := executionKind(ctx, tx, c.Receipt.RunGroupID)
		if err != nil {
			return err
		}
		if kind != constants.ExecutionKindProduct {
			return xerror.ErrExecutionNotFound
		}
		current, err := readProduct(ctx, tx, c.Receipt.RunGroupID)
		if err != nil {
			return err
		}
		stored, found, err := readProductMutation(ctx, tx, c.Receipt.RequestID)
		if err != nil {
			return err
		}
		if found {
			if !stored.Matches(c.Receipt) || !current.Equal(c.Candidate) {
				return xerror.ErrProductRunConflict
			}
			ack = execution.ProductRenewalAck{Receipt: stored, Replayed: true}
			return nil
		}
		var status string
		if err := tx.QueryRowContext(ctx, "SELECT status FROM run_groups WHERE id=?", c.Receipt.RunGroupID).Scan(&status); err != nil {
			return storageError(ctx, "read_product_renewal_state", err)
		}
		if status != constants.ExecutionRunning && status != constants.ExecutionPaused {
			return xerror.ErrExecutionControlState
		}
		if reauthorize && (status != constants.ExecutionPaused || current.AuthorizationState != string(constants.ProductAuthorizationExpired) || c.Expected.AuthorizationState != string(constants.ProductAuthorizationExpired)) {
			return xerror.ErrExecutionControlState
		}
		if !current.Equal(c.Expected) {
			return xerror.ErrExecutionStaleState
		}
		if !c.Expected.Equal(c.Candidate) {
			if reauthorize {
				if err := tx.updateExpected(ctx, "replace_product_authorization", `UPDATE product_run_provenance SET runtime_session_id=?,lease_sequence=?,refresh_after=?,expires_at=?,authorization_state='ACTIVE',renewal_reason=NULL WHERE run_group_id=? AND runtime_session_id=? AND lease_family_id=? AND lease_sequence=? AND authorization_state='EXPIRED'`,
					c.Candidate.RuntimeSessionID, c.Candidate.Sequence, c.Candidate.RefreshAfter.UnixMilli(), c.Candidate.ExpiresAt.UnixMilli(), c.Receipt.RunGroupID, c.Expected.RuntimeSessionID, c.Expected.LeaseFamilyID, c.Expected.Sequence); err != nil {
					return err
				}
			} else if err := tx.updateExpected(ctx, "advance_product_authorization", `UPDATE product_run_provenance SET lease_sequence=?,refresh_after=?,expires_at=?,authorization_state='ACTIVE',renewal_reason=NULL WHERE run_group_id=? AND runtime_session_id=? AND lease_family_id=? AND lease_sequence=?`,
				c.Candidate.Sequence, c.Candidate.RefreshAfter.UnixMilli(), c.Candidate.ExpiresAt.UnixMilli(), c.Receipt.RunGroupID, c.Expected.RuntimeSessionID, c.Expected.LeaseFamilyID, c.Expected.Sequence); err != nil {
				return err
			}
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO product_authorization_mutations(request_id,operation,run_group_id,runtime_session_id,lease_family_id,lease_id,lease_sequence,request_fingerprint,created_at) VALUES(?,?,?,?,?,?,?,?,?)`,
			c.Receipt.RequestID, c.Receipt.Operation, c.Receipt.RunGroupID, c.Receipt.RuntimeSessionID, c.Receipt.LeaseFamilyID, c.Receipt.LeaseID, c.Receipt.Sequence, c.Receipt.Fingerprint, c.Receipt.CreatedAt.UnixMilli())
		if err != nil {
			return storageError(ctx, "insert_product_mutation", err)
		}
		if !c.Expected.Equal(c.Candidate) {
			p := c.Candidate
			p.AuthorizationState, p.RenewalReason = string(constants.ProductAuthorizationActive), ""
			event, err := execution.ProductAuthorizationEvent(c.Receipt.RunGroupID, p, c.Receipt.CreatedAt)
			if err != nil {
				return err
			}
			if _, err = tx.AppendEvents(ctx, []execution.PendingEvent{event}); err != nil {
				return err
			}
		}
		ack = execution.ProductRenewalAck{Receipt: c.Receipt}
		return nil
	})
	return ack, err
}

func (s *ExecutionRepository) ProductAuthorizationState(ctx context.Context, id string) (execution.ProductAuthorizationState, error) {
	var state execution.ProductAuthorizationState
	err := s.withReadTx(ctx, func(tx Tx) error {
		kind, err := executionKind(ctx, tx, id)
		if err != nil {
			return err
		}
		if kind != constants.ExecutionKindProduct {
			return xerror.ErrExecutionNotFound
		}
		p, err := readProduct(ctx, tx, id)
		if err != nil {
			return err
		}
		state.Provenance = *p
		if err := tx.QueryRowContext(ctx, "SELECT status FROM run_groups WHERE id=?", id).Scan(&state.Status); err != nil {
			return storageError(ctx, "read_product_authorization_state", err)
		}
		return nil
	})
	return state, err
}
