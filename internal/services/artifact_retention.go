package services

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/A2MaTex/a2matex-runtime/internal/execution"
	"github.com/A2MaTex/a2matex-runtime/internal/platform/artifactstore"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
	xerror "github.com/A2MaTex/a2matex-runtime/pkg/x-error"
)

func (s *ArtifactService) reserveArtifact(ctx context.Context, a execution.Artifact) error {
	if err := s.lock(ctx); err != nil {
		return err
	}
	if s.fits(a.ByteLength) {
		s.reserve(ctx, a)
		s.unlock()
		return nil
	}
	s.demand = max(s.demand, a.ByteLength)
	s.parked = false
	if s.reclaiming {
		s.logCapacity(ctx, "capacity_reclamation_busy")
		s.unlock()
		return artifactCapacity("capacity_reclamation_busy")
	}
	s.reclaiming = true
	s.unlock()
	defer func() { s.gate <- struct{}{}; s.reclaiming = false; s.unlock(); s.repository.NotifyMaintenance() }()
	var after execution.ArtifactPosition
	for examined := 0; examined <= s.capacity.Files; {
		end, n, err := s.reclaimBatch(ctx, &after)
		if err != nil {
			return err
		}
		examined += n
		if err := s.lock(ctx); err != nil {
			return err
		}
		if s.fits(a.ByteLength) {
			s.reserve(ctx, a)
			s.unlock()
			return nil
		}
		if end || n == 0 {
			s.parked = true
			s.logCapacity(ctx, "all_capacity_protected_or_unavailable")
			s.unlock()
			return artifactCapacity("all_capacity_protected_or_unavailable")
		}
		s.unlock()
		timer := time.NewTimer(constants.MaintenanceCatchUpInterval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
	return artifactCapacity("capacity_traversal_exhausted")
}

func (s *ArtifactService) reserve(ctx context.Context, a execution.Artifact) {
	s.entries[a.ID] = &artifactEntry{usage: artifactstore.Usage{Bytes: a.ByteLength, Files: 1}, staged: true, writing: true}
	s.usage.Bytes += a.ByteLength
	s.usage.Files++
	s.beginIO()
	s.logger.DebugContext(ctx, "screenshot storage reserved", "component", "artifact_store", "event", "artifact_capacity_reserved",
		"operation", "reserve_artifact_capacity", "reserved_bytes", a.ByteLength, "owned_bytes", s.usage.Bytes, "owned_files", s.usage.Files)
	if s.fits(s.demand) {
		s.demand = 0
	}
}

func (s *ArtifactService) logCapacity(ctx context.Context, reason string) {
	s.logger.WarnContext(ctx, "screenshot storage capacity unavailable", "component", "artifact_store", "event", "artifact_capacity_unavailable",
		"operation", "reserve_artifact_capacity", "reason", reason, "owned_bytes", s.usage.Bytes, "owned_files", s.usage.Files, "error_code", constants.PersistenceFailed)
}

// MaintainArtifacts is called by the existing T04 owner, never a new worker.
// A parked demand wakes only when publication, discard or read ownership changes.
func (s *ArtifactService) MaintainArtifacts(ctx context.Context) (bool, error) {
	if err := s.lock(ctx); err != nil {
		return false, err
	}
	deferred := s.hasDeferred()
	if s.reclaiming || (!deferred && (s.demand == 0 || s.parked)) {
		s.unlock()
		return false, nil
	}
	if !deferred && s.fits(s.demand) {
		s.demand = 0
		s.after = execution.ArtifactPosition{}
		s.unlock()
		return false, nil
	}
	s.reclaiming = true
	after := s.after
	s.unlock()
	end, _, err := s.reclaimBatch(ctx, &after)
	s.gate <- struct{}{}
	s.reclaiming = false
	s.after = after
	if end {
		s.after = execution.ArtifactPosition{}
		s.parked = true
	}
	more := !end && (s.demand != 0 || s.hasDeferred())
	s.unlock()
	if errors.Is(err, xerror.ErrArtifactBusy) {
		err = errors.Join(err, xerror.ErrExecutionBusy)
	}
	return more, err
}

func (s *ArtifactService) hasDeferred() bool {
	for _, e := range s.entries {
		if (e.deferred || e.releaseRequested) && !e.staged && !e.writing && !e.removing && e.readers == 0 {
			return true
		}
	}
	return false
}

// reclaimBatch serializes metadata expiration with acquisition/publication,
// then releases the gate and transaction before bounded physical file work.
func (s *ArtifactService) reclaimBatch(ctx context.Context, after *execution.ArtifactPosition) (bool, int, error) {
	if err := s.lock(ctx); err != nil {
		return true, 0, err
	}
	ids := make([]string, 0, constants.ArtifactEvictionBatch)
	releases := make([]string, 0, constants.ArtifactEvictionBatch)
	for id, e := range s.entries {
		if !e.staged && !e.removing && !e.writing && e.readers == 0 {
			if e.deferred {
				ids = append(ids, id)
			} else if e.releaseRequested {
				releases = append(releases, id)
			}
			if len(ids)+len(releases) == constants.ArtifactEvictionBatch {
				break
			}
		}
	}
	end := false
	if len(releases) != 0 {
		metadata, err := s.repository.LookupArtifacts(ctx, releases)
		if err != nil {
			s.unlock()
			return true, 0, err
		}
		selected := make([]execution.Artifact, 0, len(releases))
		for _, id := range releases {
			a, ok := metadata[id]
			if !ok {
				s.unlock()
				return true, 0, s.fatal("verify_artifact_release_metadata", xerror.ErrRecoveryIntegrity)
			}
			selected = append(selected, a)
		}
		if err := s.expire(ctx, selected); err != nil {
			s.unlock()
			return true, 0, err
		}
		for _, id := range releases {
			s.entries[id].deferred = true
			ids = append(ids, id)
		}
	}
	examined := len(ids)
	if len(ids) == 0 {
		page, err := s.repository.ArtifactPage(ctx, *after)
		if err != nil {
			s.unlock()
			return true, 0, err
		}
		examined = len(page)
		end = len(page) < constants.ArtifactEvictionBatch
		selected := make([]execution.Artifact, 0, len(page))
		var reclaimBytes int64
		reclaimFiles := 0
		for i, a := range page {
			*after = execution.ArtifactPosition{CreatedAt: a.CreatedAt, ID: a.ID}
			e := s.entries[a.ID]
			if e == nil {
				s.unlock()
				return true, examined, s.fatal("select_artifact_expiration", xerror.ErrRecoveryIntegrity)
			}
			if !e.staged && !e.writing && !e.removing && !e.deferred && e.readers == 0 {
				selected = append(selected, a)
				reclaimBytes += e.usage.Bytes
				reclaimFiles += e.usage.Files
				if s.usage.Bytes-reclaimBytes <= s.capacity.Bytes-s.demand && s.usage.Files-reclaimFiles < s.capacity.Files {
					end = end && i == len(page)-1
					break
				}
			}
		}
		if len(selected) != 0 {
			if err := s.expire(ctx, selected); err != nil {
				s.unlock()
				return true, examined, err
			}
			for _, a := range selected {
				s.entries[a.ID].deferred = true
				ids = append(ids, a.ID)
			}
		}
	}
	if len(ids) == 0 {
		s.unlock()
		return end, examined, nil
	}
	for _, id := range ids {
		s.entries[id].removing = true
	}
	s.beginIO()
	s.unlock()
	err := s.removeOwned(ctx, ids)
	return end, examined, err
}

// expire runs under publication exclusion. An uncertain delete never authorizes
// unlink until a bounded internal read-back confirms every selected row absent.
func (s *ArtifactService) expire(ctx context.Context, artifacts []execution.Artifact) error {
	err := s.repository.ExpireArtifacts(ctx, artifacts)
	if !errors.Is(err, xerror.ErrExecutionCommitUnknown) {
		return err
	}
	ids := make([]string, len(artifacts))
	for i, a := range artifacts {
		ids[i] = a.ID
	}
	metadata, readErr := s.repository.LookupArtifacts(ctx, ids)
	if readErr != nil || (len(metadata) != 0 && len(metadata) != len(artifacts)) {
		return s.fatal("reconcile_artifact_expiration", errors.Join(err, readErr))
	}
	if len(metadata) == 0 {
		s.repository.NotifyMaintenance()
		return nil
	}
	return err // Preserve files when the transaction did not become visible.
}

// removeOwned always settles IO ownership and retains charges on failed stat or
// unlink. UUIDs cannot be reused while any file/removal ownership remains.
func (s *ArtifactService) removeOwned(ctx context.Context, ids []string) error {
	started := time.Now()
	var failure error
	var removedBytes int64
	removedFiles := 0
	for _, id := range ids {
		err := s.files.RemoveFiles(ctx, id)
		inspectCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), constants.CheckpointTimeout)
		usage, inspectErr := s.files.Usage(inspectCtx, id)
		cancel()
		s.gate <- struct{}{}
		e := s.entries[id]
		e.removing = false
		if inspectErr == nil && usage.Bytes <= e.usage.Bytes && usage.Files <= e.usage.Files {
			removedBytes += e.usage.Bytes - usage.Bytes
			removedFiles += e.usage.Files - usage.Files
			s.updateUsage(id, e, usage)
		} else if inspectErr == nil {
			inspectErr = xerror.ErrRecoveryIntegrity
		}
		s.unlock()
		if inspectErr != nil && !errors.Is(inspectErr, xerror.ErrArtifactBusy) {
			failure = errors.Join(failure, s.fatal("reconcile_artifact_removal", inspectErr))
		} else if inspectErr != nil {
			failure = errors.Join(failure, inspectErr)
		}
		failure = errors.Join(failure, err)
	}
	s.gate <- struct{}{}
	s.endIO()
	bytes, files := s.usage.Bytes, s.usage.Files
	s.unlock()
	if removedFiles != 0 || failure != nil {
		event := "artifact_retention_completed"
		level := slog.LevelDebug
		if failure != nil {
			event = "artifact_removal_deferred"
			level = slog.LevelError
		}
		s.logger.Log(ctx, level, "artifact retention batch settled", "component", "artifact_store", "event", event, "operation", "remove_artifact_files",
			"files_removed", removedFiles, "bytes_removed", removedBytes, "owned_files", files, "owned_bytes", bytes, "duration_ms", time.Since(started).Milliseconds())
	}
	return failure
}
