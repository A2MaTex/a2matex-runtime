package repositories

import (
	"context"
	"database/sql"
	"errors"
	"strconv"

	"github.com/A2MaTex/a2matex-runtime/internal/execution"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
	xerror "github.com/A2MaTex/a2matex-runtime/pkg/x-error"
)

const runColumns = "SELECT id,request_id,status,created_at,finished_at FROM run_groups "

func (s *ExecutionRepository) ActiveSnapshot(ctx context.Context) (execution.Snapshot, error) {
	return s.snapshot(ctx, runColumns+"WHERE status IN ('RUNNING','PAUSED')")
}

func (s *ExecutionRepository) SnapshotByID(ctx context.Context, id string) (execution.Snapshot, error) {
	if !execution.ValidID(id) {
		return execution.Snapshot{}, xerror.ErrExecutionInvalidInput
	}
	return s.snapshot(ctx, runColumns+"WHERE id = ?", id)
}

func (s *ExecutionRepository) snapshot(ctx context.Context, query string, args ...any) (execution.Snapshot, error) {
	var snapshot execution.Snapshot
	err := s.withReadTx(ctx, func(tx Tx) error {
		return readSnapshot(ctx, tx, &snapshot, query, args...)
	})
	if err != nil {
		return execution.Snapshot{}, err
	}
	return snapshot, nil
}

// readSnapshot shares mapping between normal reads and the admission write transaction.
func readSnapshot(ctx context.Context, tx Tx, snapshot *execution.Snapshot, query string, args ...any) error {
	group := &snapshot.RunGroup
	var created int64
	var finished sql.NullInt64
	err := tx.QueryRowContext(ctx, query, args...).Scan(&group.ID, &group.RequestID, &group.Status, &created, &finished)
	if errors.Is(err, sql.ErrNoRows) {
		return xerror.ErrExecutionNotFound
	}
	if err != nil {
		return storageError(ctx, "read_run_group", err)
	}
	group.CreatedAt, group.FinishedAt = stamp(created), nullableStamp(finished)
	kind, kindErr := executionKind(ctx, tx, group.ID)
	if kindErr != nil {
		return kindErr
	}
	if kind == constants.ExecutionKindProduct {
		snapshot.Product, err = readProduct(ctx, tx, group.ID)
		if err != nil {
			return err
		}
	}

	snapshot.DeviceExecutions, err = readDevices(ctx, tx, group.ID)
	if err != nil {
		return err
	}
	for _, device := range snapshot.DeviceExecutions {
		countStatus(&group.Summary, device.Status)
	}
	var cursor int64
	if err := tx.QueryRowContext(ctx, "SELECT last_committed_cursor FROM event_stream_state WHERE id = 1").Scan(&cursor); err != nil {
		return storageError(ctx, "read_snapshot_watermark", err)
	}
	snapshot.Cursor = strconv.FormatInt(cursor, 10)
	return nil
}

func readDevices(ctx context.Context, tx Tx, groupID string) ([]execution.DeviceExecution, error) {
	const query = `SELECT id,adb_serial,status,next_node_id,created_at,started_at,finished_at,terminal_error_json
		FROM device_executions WHERE run_group_id = ? ORDER BY admission_ordinal,id`
	rows, err := tx.QueryContext(ctx, query, groupID)
	if err != nil {
		return nil, storageError(ctx, "read_run_devices", err)
	}
	defer rows.Close()

	devices := make([]execution.DeviceExecution, 0)
	for rows.Next() {
		var device execution.DeviceExecution
		var created int64
		var started, finished sql.NullInt64
		var terminalError []byte
		if err := rows.Scan(&device.ID, &device.ADBSerial, &device.Status, &device.NextNodeID, &created,
			&started, &finished, &terminalError); err != nil {
			return nil, storageError(ctx, "decode_device_state", err)
		}
		device.CreatedAt, device.StartedAt, device.FinishedAt = stamp(created), nullableStamp(started), nullableStamp(finished)
		device.TerminalError = terminalError
		devices = append(devices, device)
	}
	if err := rows.Err(); err != nil || len(devices) == 0 {
		return nil, storageError(ctx, "verify_run_devices", err)
	}
	return devices, nil
}

func countStatus(summary *execution.RunSummary, status string) {
	summary.Total++
	switch status {
	case "QUEUED":
		summary.Queued++
	case "RUNNING":
		summary.Running++
	case "PAUSED":
		summary.Paused++
	case "SUCCEEDED":
		summary.Succeeded++
	case "FAILED":
		summary.Failed++
	case "CANCELLED":
		summary.Cancelled++
	case "INTERRUPTED":
		summary.Interrupted++
	}
}

func (s *ExecutionRepository) Attempts(ctx context.Context, deviceID string, afterSequence int64, limit int) (execution.AttemptPage, error) {
	if !execution.ValidID(deviceID) || afterSequence < 0 || limit < 0 || limit > constants.MaxAttemptPageSize {
		return execution.AttemptPage{}, xerror.ErrExecutionInvalidInput
	}
	if limit == 0 {
		limit = constants.MaxAttemptPageSize
	}
	page := execution.AttemptPage{Attempts: make([]execution.NodeAttempt, 0)}
	err := s.withReadTx(ctx, func(tx Tx) error {
		var exists bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM device_executions d JOIN run_groups g ON g.id=d.run_group_id WHERE d.id = ? AND g.execution_kind='DEVELOPMENT')", deviceID).Scan(&exists); err != nil {
			return storageError(ctx, "look_up_attempt_owner", err)
		}
		if !exists {
			return xerror.ErrExecutionNotFound
		}
		var first sql.NullInt64
		if err := tx.QueryRowContext(ctx, "SELECT min(sequence) FROM node_attempts WHERE device_execution_id = ?", deviceID).Scan(&first); err != nil {
			return storageError(ctx, "read_first_retained_attempt", err)
		}
		if first.Valid {
			page.FirstRetainedSequence = &first.Int64
			page.HistoryTruncated = first.Int64 > 1
		}
		previous := afterSequence
		const query = `SELECT id,sequence,node_id,attempt_number,status,started_at,finished_at,output_json,error_json
			FROM node_attempts WHERE device_execution_id = ? AND sequence > ? ORDER BY sequence LIMIT ?`
		rows, err := tx.QueryContext(ctx, query, deviceID, afterSequence, limit+1)
		if err != nil {
			return storageError(ctx, "read_attempt_history", err)
		}
		defer rows.Close()
		for rows.Next() {
			if len(page.Attempts) == limit {
				next := page.Attempts[len(page.Attempts)-1].Sequence
				page.NextAfterSequence = &next
				break
			}
			attempt := execution.NodeAttempt{DeviceExecutionID: deviceID}
			var started int64
			var finished sql.NullInt64
			var output, attemptError []byte
			if err := rows.Scan(&attempt.ID, &attempt.Sequence, &attempt.NodeID, &attempt.AttemptNumber,
				&attempt.Status, &started, &finished, &output, &attemptError); err != nil {
				return storageError(ctx, "decode_attempt_history", err)
			}
			attempt.StartedAt, attempt.FinishedAt = stamp(started), nullableStamp(finished)
			attempt.Output, attempt.Error = output, attemptError
			// Both sequences are nonnegative and ordered: subtraction avoids
			// overflowing afterSequence+1 at the largest accepted cursor.
			page.HistoryTruncated = page.HistoryTruncated || attempt.Sequence-previous > 1
			previous = attempt.Sequence
			page.Attempts = append(page.Attempts, attempt)
		}
		if err := rows.Err(); err != nil {
			return storageError(ctx, "read_attempt_history_page", err)
		}
		if err := rows.Close(); err != nil {
			return storageError(ctx, "close_attempt_history_page", err)
		}
		return nil
	})
	if err != nil {
		return execution.AttemptPage{}, err
	}
	return page, nil
}
