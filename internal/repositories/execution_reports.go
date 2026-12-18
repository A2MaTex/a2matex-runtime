package repositories

import (
	"context"
	"database/sql"
	"errors"

	"github.com/A2MaTex/a2matex-runtime/internal/execution"
	xerror "github.com/A2MaTex/a2matex-runtime/pkg/x-error"
)

// ReadReportPage releases its read transaction before callers validate or encode JSON.
func (s *ExecutionRepository) ReadReportPage(ctx context.Context, query execution.ReportQuery) (execution.StoredReportPage, error) {
	if !query.Valid() {
		return execution.StoredReportPage{}, xerror.ErrExecutionInvalidInput
	}
	page := execution.StoredReportPage{Devices: make([]execution.StoredDeviceReport, 0, query.Limit)}
	err := s.withReadTx(ctx, func(tx Tx) error {
		var schema sql.NullString
		err := tx.QueryRowContext(ctx, `SELECT status,report_schema_json FROM run_groups WHERE id=? AND execution_kind=?`, query.RunGroupID, query.Kind).Scan(&page.Status, &schema)
		if errors.Is(err, sql.ErrNoRows) {
			return xerror.ErrExecutionNotFound
		}
		if err != nil {
			return storageError(ctx, "read_report_group", err)
		}
		if schema.Valid {
			page.Schema = []byte(schema.String)
		}
		const devices = `SELECT id,adb_serial,status,admission_ordinal,created_at,report_values_json,report_sequence,report_updated_at
			FROM device_executions WHERE run_group_id=? AND admission_ordinal>? ORDER BY admission_ordinal LIMIT ?`
		rows, err := tx.QueryContext(ctx, devices, query.RunGroupID, query.AfterOrdinal, query.Limit+1)
		if err != nil {
			return storageError(ctx, "read_report_page", err)
		}
		defer rows.Close()
		for rows.Next() {
			if len(page.Devices) == query.Limit {
				next := page.Devices[len(page.Devices)-1].Ordinal
				page.NextAfterOrdinal = &next
				break
			}
			var device execution.StoredDeviceReport
			var values sql.NullString
			var sequence, updated sql.NullInt64
			if err := rows.Scan(&device.ID, &device.ADBSerial, &device.Status, &device.Ordinal, &device.CreatedAt, &values, &sequence, &updated); err != nil {
				return storageError(ctx, "decode_report_device", err)
			}
			if values.Valid != sequence.Valid || values.Valid != updated.Valid {
				return xerror.WithOperation("read_report_page", xerror.ErrExecutionPersistence)
			}
			if values.Valid {
				device.Report = &execution.DeviceReport{Values: []byte(values.String), Sequence: sequence.Int64, UpdatedAt: updated.Int64}
			}
			page.Devices = append(page.Devices, device)
		}
		if err := rows.Err(); err != nil {
			return storageError(ctx, "read_report_page", err)
		}
		return nil
	})
	if err != nil {
		return execution.StoredReportPage{}, err
	}
	return page, nil
}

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
