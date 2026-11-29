package repositories

import (
	"context"
	"strings"

	"github.com/A2MaTex/a2matex-runtime/internal/execution"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
	xerror "github.com/A2MaTex/a2matex-runtime/pkg/x-error"
)

// PruneAttempts examines one indexed page, including protected rows, and rechecks
// eligibility in a set deletion. Keeping every device's latest row preserves the
// checkpoint sequence fence and uncertain-commit read-back evidence.
func (s *ExecutionRepository) PruneAttempts(ctx context.Context, after execution.AttemptSweepPosition) (execution.AttemptPruneResult, error) {
	if after.Sequence < 0 || (after.DeviceExecutionID == "" && after.Sequence != 0) ||
		(after.DeviceExecutionID != "" && (!execution.ValidID(after.DeviceExecutionID) || after.Sequence == 0)) {
		return execution.AttemptPruneResult{}, xerror.ErrExecutionInvalidInput
	}
	var result execution.AttemptPruneResult
	err := s.WithWriteTx(ctx, func(tx Tx) error {
		const page = `SELECT id,device_execution_id,sequence FROM node_attempts
WHERE (device_execution_id,sequence) > (?,?) ORDER BY device_execution_id,sequence LIMIT ?`
		rows, err := tx.QueryContext(ctx, page, after.DeviceExecutionID, after.Sequence, constants.AttemptPruneBatchSize)
		if err != nil {
			return storageError(ctx, "scan_attempt_retention_page", err)
		}
		defer rows.Close()
		ids := make([]any, 0, constants.AttemptPruneBatchSize)
		for rows.Next() {
			var id string
			if err := rows.Scan(&id, &result.Next.DeviceExecutionID, &result.Next.Sequence); err != nil {
				return storageError(ctx, "decode_attempt_retention_page", err)
			}
			ids = append(ids, id)
		}
		if err := rows.Err(); err != nil {
			return storageError(ctx, "read_attempt_retention_page", err)
		}
		if err := rows.Close(); err != nil {
			return storageError(ctx, "close_attempt_retention_page", err)
		}
		result.Examined = len(ids)
		result.End = len(ids) < constants.AttemptPruneBatchSize
		if len(ids) == 0 {
			return nil
		}
		const eligible = `) AND a.status <> 'RUNNING' AND a.finished_at IS NOT NULL
AND NOT EXISTS (SELECT 1 FROM execution_events e WHERE e.node_attempt_id = a.id)
AND NOT EXISTS (SELECT 1 FROM artifacts f WHERE f.attempt_id = a.id)
AND EXISTS (SELECT 1 FROM node_attempts newer
WHERE newer.device_execution_id = a.device_execution_id AND newer.sequence > a.sequence)`
		query := `DELETE FROM node_attempts AS a WHERE a.id IN (` + strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",") + eligible
		deleted, err := tx.ExecContext(ctx, query, ids...)
		if err != nil {
			return storageError(ctx, "prune_completed_attempts", err)
		}
		removed, err := deleted.RowsAffected()
		if err != nil {
			return storageError(ctx, "count_pruned_attempts", err)
		}
		result.Removed = int(removed)
		return nil
	})
	if err != nil {
		return execution.AttemptPruneResult{}, err
	}
	return result, nil
}
