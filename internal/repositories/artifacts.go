package repositories

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"github.com/A2MaTex/a2matex-runtime/internal/execution"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
	xerror "github.com/A2MaTex/a2matex-runtime/pkg/x-error"
)

var _ execution.ArtifactRepository = (*ExecutionRepository)(nil)

const artifactFields = `id, attempt_id, file_key, media_type, byte_length, width, height, digest, created_at`

func (s *ExecutionRepository) ArtifactByID(ctx context.Context, id string) (execution.Artifact, error) {
	db := s.store.DB()
	if db == nil {
		return execution.Artifact{}, missingStore(ctx, "open_artifact_metadata")
	}
	return readArtifact(ctx, db.QueryRowContext(ctx, `SELECT `+artifactFields+` FROM artifacts WHERE id = ? AND EXISTS(SELECT 1 FROM node_attempts n JOIN device_executions d ON d.id=n.device_execution_id JOIN run_groups g ON g.id=d.run_group_id WHERE n.id=artifacts.attempt_id AND g.execution_kind='DEVELOPMENT')`, id))
}

// ArtifactsForUpload serves trusted run/device-scoped access of either kind.
// ArtifactByID intentionally retains its Development-only public boundary.
func (s *ExecutionRepository) ArtifactsForUpload(ctx context.Context, scope execution.ArtifactScope, ids []string) (map[string]execution.Artifact, error) {
	if !scope.Valid() || len(ids) == 0 || len(ids) > constants.RuntimeIRMaxFields {
		return nil, xerror.ErrExecutionInvalidInput
	}
	args := make([]any, 0, len(ids)+2)
	for _, id := range ids {
		if !execution.ValidID(id) {
			return nil, xerror.ErrExecutionInvalidInput
		}
		args = append(args, id)
	}
	args = append(args, scope.DeviceExecutionID, scope.RunGroupID)
	db := s.store.DB()
	if db == nil {
		return nil, missingStore(ctx, "read_upload_artifacts")
	}
	query := "SELECT " + artifactFields + " FROM artifacts WHERE id IN (" + strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",") + `) AND EXISTS (
SELECT 1 FROM node_attempts n JOIN device_executions d ON d.id=n.device_execution_id
WHERE n.id=artifacts.attempt_id AND d.id=? AND d.run_group_id=?
AND n.status='SUCCEEDED' AND n.finished_at IS NOT NULL)`
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, storageError(ctx, "read_upload_artifacts", err)
	}
	defer rows.Close()
	result := make(map[string]execution.Artifact, len(ids))
	for rows.Next() {
		var a execution.Artifact
		if err := scanArtifact(rows, &a); err != nil {
			return nil, storageError(ctx, "decode_upload_artifact", err)
		}
		if !a.Valid() {
			return nil, xerror.WithOperation("validate_upload_artifact", xerror.ErrRecoveryIntegrity)
		}
		result[a.ID] = a
	}
	if err := rows.Err(); err != nil {
		return nil, storageError(ctx, "read_upload_artifacts", err)
	}
	return result, nil
}

func (tx Tx) InsertArtifact(ctx context.Context, artifact execution.Artifact) error {
	const query = `INSERT INTO artifacts (` + artifactFields + `) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`
	return tx.updateExpected(ctx, "insert_artifact", query, artifact.ID, artifact.AttemptID, artifact.FileKey,
		artifact.MediaType, artifact.ByteLength, artifact.Width, artifact.Height, artifact.Digest, artifact.CreatedAt)
}

func (tx Tx) artifactByAttempt(ctx context.Context, attemptID string) (*execution.Artifact, error) {
	artifact, err := readArtifact(ctx, tx.QueryRowContext(ctx,
		`SELECT `+artifactFields+` FROM artifacts WHERE attempt_id = ?`, attemptID))
	if errors.Is(err, xerror.ErrExecutionNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &artifact, nil
}

func readArtifact(ctx context.Context, row *sql.Row) (execution.Artifact, error) {
	var artifact execution.Artifact
	err := row.Scan(&artifact.ID, &artifact.AttemptID, &artifact.FileKey, &artifact.MediaType,
		&artifact.ByteLength, &artifact.Width, &artifact.Height, &artifact.Digest, &artifact.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return execution.Artifact{}, xerror.ErrExecutionNotFound
	}
	if err != nil {
		return execution.Artifact{}, storageError(ctx, "read_artifact_metadata", err)
	}
	return artifact, nil
}
