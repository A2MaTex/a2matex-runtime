package repositories

import (
	"context"
	"database/sql"
	"errors"

	"github.com/A2MaTex/a2matex-runtime/internal/execution"
	xerror "github.com/A2MaTex/a2matex-runtime/pkg/x-error"
)

// ReportState performs structural scanning only; services validate the stored contract.
func (tx Tx) ReportState(ctx context.Context, ref execution.AttemptRef) (execution.ReportState, error) {
	const query = `SELECT g.report_schema_json, d.report_values_json, d.report_sequence, d.report_updated_at
		FROM device_executions d JOIN run_groups g ON g.id=d.run_group_id
		WHERE g.id=? AND d.id=?`
	var schema, values sql.NullString
	var sequence, updated sql.NullInt64
	if err := tx.QueryRowContext(ctx, query, ref.RunGroupID, ref.DeviceExecutionID).Scan(&schema, &values, &sequence, &updated); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return execution.ReportState{}, xerror.ErrExecutionNotFound
		}
		return execution.ReportState{}, storageError(ctx, "read_device_report", err)
	}
	if values.Valid != sequence.Valid || values.Valid != updated.Valid {
		return execution.ReportState{}, xerror.WithOperation("read_device_report", xerror.ErrExecutionPersistence)
	}
	var state execution.ReportState
	if schema.Valid {
		state.Schema = []byte(schema.String)
	}
	if values.Valid {
		state.Report = &execution.DeviceReport{Values: []byte(values.String), Sequence: sequence.Int64, UpdatedAt: updated.Int64}
	}
	return state, nil
}

func (tx Tx) ReplaceDeviceReport(ctx context.Context, ref execution.AttemptRef, report execution.DeviceReport) error {
	const query = `UPDATE device_executions SET report_values_json=?, report_sequence=?, report_updated_at=?
		WHERE id=? AND run_group_id=? AND status='RUNNING' AND next_node_id=?
		AND (report_sequence IS NULL OR report_sequence<?)
		AND EXISTS(SELECT 1 FROM run_groups g WHERE g.id=device_executions.run_group_id AND g.status='RUNNING' AND g.report_schema_json IS NOT NULL)
		AND EXISTS(SELECT 1 FROM node_attempts a WHERE a.id=? AND a.device_execution_id=device_executions.id
			AND a.node_id=? AND a.sequence=? AND a.status='SUCCEEDED')`
	return tx.updateExpected(ctx, "replace_device_report", query, string(report.Values), report.Sequence, report.UpdatedAt,
		ref.DeviceExecutionID, ref.RunGroupID, ref.NodeID, report.Sequence, ref.AttemptID, ref.NodeID, report.Sequence)
}
