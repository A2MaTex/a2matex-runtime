package repositories

import (
	"context"
	"strings"

	"github.com/A2MaTex/a2matex-runtime/internal/execution"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
	xerror "github.com/A2MaTex/a2matex-runtime/pkg/x-error"
)

// LookupArtifacts is the bounded internal inventory for both execution kinds.
// Unlike ArtifactByID, it must not hide Product-owned files during recovery.
func (s *ExecutionRepository) LookupArtifacts(ctx context.Context, ids []string) (map[string]execution.Artifact, error) {
	if len(ids) > constants.ArtifactEvictionBatch {
		return nil, xerror.ErrExecutionInvalidInput
	}
	result := make(map[string]execution.Artifact, len(ids))
	if len(ids) == 0 {
		return result, nil
	}
	args := make([]any, len(ids))
	for i, id := range ids {
		if !execution.ValidID(id) {
			return nil, xerror.ErrExecutionInvalidInput
		}
		args[i] = id
	}
	db := s.store.DB()
	if db == nil {
		return nil, missingStore(ctx, "read_artifact_inventory")
	}
	rows, err := db.QueryContext(ctx, "SELECT "+artifactFields+" FROM artifacts WHERE id IN ("+strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")+")", args...)
	if err != nil {
		return nil, storageError(ctx, "read_artifact_inventory", err)
	}
	defer rows.Close()
	for rows.Next() {
		var a execution.Artifact
		if err := scanArtifact(rows, &a); err != nil {
			return nil, storageError(ctx, "decode_artifact_inventory", err)
		}
		if !a.Valid() {
			return nil, xerror.WithOperation("validate_artifact_inventory", xerror.ErrRecoveryIntegrity)
		}
		result[a.ID] = a
	}
	if err := rows.Err(); err != nil {
		return nil, storageError(ctx, "read_artifact_inventory", err)
	}
	return result, nil
}

// ArtifactPage uses publication order, never last-access writes or OFFSET.
func (s *ExecutionRepository) ArtifactPage(ctx context.Context, after execution.ArtifactPosition) ([]execution.Artifact, error) {
	if after.CreatedAt < 0 || (after.ID != "" && !execution.ValidID(after.ID)) {
		return nil, xerror.ErrExecutionInvalidInput
	}
	db := s.store.DB()
	if db == nil {
		return nil, missingStore(ctx, "read_artifact_retention_page")
	}
	rows, err := db.QueryContext(ctx, "SELECT "+artifactFields+" FROM artifacts WHERE (created_at,id)>(?,?) ORDER BY created_at,id LIMIT ?", after.CreatedAt, after.ID, constants.ArtifactEvictionBatch)
	if err != nil {
		return nil, storageError(ctx, "read_artifact_retention_page", err)
	}
	defer rows.Close()
	page := make([]execution.Artifact, 0, constants.ArtifactEvictionBatch)
	for rows.Next() {
		var a execution.Artifact
		if err := scanArtifact(rows, &a); err != nil {
			return nil, storageError(ctx, "decode_artifact_retention_page", err)
		}
		if !a.Valid() {
			return nil, xerror.WithOperation("validate_artifact_retention_page", xerror.ErrRecoveryIntegrity)
		}
		page = append(page, a)
	}
	if err := rows.Err(); err != nil {
		return nil, storageError(ctx, "read_artifact_retention_page", err)
	}
	return page, nil
}

// ExpireArtifacts removes availability, not the attempt or its output/events.
// The service excludes staged work/readers and unlinks only after known commit.
func (s *ExecutionRepository) ExpireArtifacts(ctx context.Context, artifacts []execution.Artifact) error {
	if len(artifacts) == 0 || len(artifacts) > constants.ArtifactEvictionBatch {
		return xerror.ErrExecutionInvalidInput
	}
	args := make([]any, len(artifacts))
	for i, a := range artifacts {
		if !a.Valid() {
			return xerror.ErrExecutionInvalidInput
		}
		args[i] = a.ID
	}
	err := s.WithWriteTx(ctx, func(tx Tx) error {
		query := `DELETE FROM artifacts WHERE id IN (` + strings.TrimSuffix(strings.Repeat("?,", len(args)), ",") + `) AND EXISTS (
SELECT 1 FROM node_attempts a WHERE a.id=artifacts.attempt_id AND a.status<>'RUNNING' AND a.finished_at IS NOT NULL)`
		result, err := tx.ExecContext(ctx, query, args...)
		if err != nil {
			return storageError(ctx, "expire_artifact_metadata", err)
		}
		n, err := result.RowsAffected()
		if err != nil {
			return storageError(ctx, "count_expired_artifacts", err)
		}
		if n != int64(len(args)) {
			return xerror.WithOperation("verify_artifact_expiration_ownership", xerror.ErrRecoveryIntegrity)
		}
		return nil
	})
	if err == nil {
		s.NotifyMaintenance()
	}
	return err
}

func scanArtifact(row interface{ Scan(...any) error }, a *execution.Artifact) error {
	return row.Scan(&a.ID, &a.AttemptID, &a.FileKey, &a.MediaType, &a.ByteLength, &a.Width, &a.Height, &a.Digest, &a.CreatedAt)
}
