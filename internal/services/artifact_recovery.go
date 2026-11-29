package services

import (
	"context"
	"errors"
	"time"

	"github.com/A2MaTex/a2matex-runtime/internal/execution"
	"github.com/A2MaTex/a2matex-runtime/internal/platform/artifactstore"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
	xerror "github.com/A2MaTex/a2matex-runtime/pkg/x-error"
)

// recoverArtifacts runs before any producer/download/maintenance is admitted.
// Legacy inventory is streamed; its lifetime size never becomes a RAM ID map.
func (s *ArtifactService) recoverArtifacts(ctx context.Context, files artifactFiles) error {
	// Remove metadata of known missing files in bounded transactional batches.
	var after execution.ArtifactPosition
	for {
		page, err := s.repository.ArtifactPage(ctx, after)
		if err != nil {
			return err
		}
		missing := make([]execution.Artifact, 0, len(page))
		for _, a := range page {
			after = execution.ArtifactPosition{CreatedAt: a.CreatedAt, ID: a.ID}
			usage, err := files.Usage(ctx, a.ID)
			if err != nil {
				return err
			}
			if usage.Files == 0 {
				missing = append(missing, a)
			}
		}
		if len(missing) > 0 {
			if err := s.expire(ctx, missing); err != nil {
				return err
			}
		}
		if len(page) < constants.ArtifactEvictionBatch {
			break
		}
	}
	// A fresh scan after removals avoids assuming an iterator stayed complete
	// while its directory was changed. A pass without deletion is stable.
	for {
		usage, entries, removed, err := s.recoverInventory(ctx, files)
		if err != nil {
			return err
		}
		if removed {
			continue
		}
		if usage.Bytes <= s.capacity.Bytes && usage.Files <= s.capacity.Files {
			s.usage, s.entries = usage, entries
			return nil
		}
		// Trim inherited over-budget stores before readiness. No live stages or
		// download handles exist yet. Keep only one page in memory.
		var position execution.ArtifactPosition
		for usage.Bytes > s.capacity.Bytes || usage.Files > s.capacity.Files {
			page, err := s.repository.ArtifactPage(ctx, position)
			if err != nil {
				return err
			}
			if len(page) == 0 {
				return xerror.WithOperation("recover_artifact_capacity", xerror.ErrExecutionPersistence)
			}
			position = execution.ArtifactPosition{CreatedAt: page[len(page)-1].CreatedAt, ID: page[len(page)-1].ID}
			selected := make([]execution.Artifact, 0, len(page))
			predicted := usage
			for _, a := range page {
				actual, err := files.Usage(ctx, a.ID)
				if err != nil {
					return err
				}
				selected = append(selected, a)
				predicted.Bytes -= actual.Bytes
				predicted.Files -= actual.Files
				if predicted.Bytes <= s.capacity.Bytes && predicted.Files <= s.capacity.Files {
					break
				}
			}
			if err := s.expire(ctx, selected); err != nil {
				return err
			}
			for _, a := range selected {
				old, err := files.Usage(ctx, a.ID)
				if err != nil {
					return err
				}
				if err := removeRecovered(ctx, files, a.ID); err != nil {
					return err
				}
				usage.Bytes -= old.Bytes
				usage.Files -= old.Files
			}
		}
		// Rebuild bounded accounting from actual files after trimming.
	}
}

func (s *ArtifactService) recoverInventory(ctx context.Context, files artifactFiles) (artifactstore.Usage, map[string]*artifactEntry, bool, error) {
	var usage artifactstore.Usage
	entries := make(map[string]*artifactEntry)
	removed := false
	skipped, err := files.Scan(ctx, func(batch []artifactstore.FileEntry) error {
		ids := make([]string, 0, len(batch))
		for _, entry := range batch {
			ids = append(ids, entry.ID)
		}
		metadata, err := s.repository.LookupArtifacts(ctx, ids)
		if err != nil {
			return err
		}
		for _, file := range batch {
			a, committed := metadata[file.ID]
			if file.Temporary || !committed {
				// RemoveFiles also checks the final name, so a temp beside a
				// committed final must be removed alone, never with that final.
				if file.Temporary && committed {
					if err := files.RemoveTemporary(ctx, file.ID); err != nil {
						return err
					}
					removed = true
					continue
				}
				if err := removeRecovered(ctx, files, file.ID); err != nil {
					if !errors.Is(err, xerror.ErrArtifactBusy) {
						return err
					}
					actual, err := files.Usage(ctx, file.ID)
					if err != nil {
						return err
					}
					usage.Bytes += actual.Bytes
					usage.Files += actual.Files
					if usage.Files <= s.capacity.Files && usage.Bytes <= s.capacity.Bytes {
						entries[file.ID] = &artifactEntry{usage: actual, deferred: true}
					} else {
						clear(entries)
					}
					continue
				}
				removed = true
				continue
			}
			if file.Bytes != a.ByteLength {
				return xerror.WithOperation("recover_artifact_length", xerror.ErrRecoveryIntegrity)
			}
			usage.Bytes += file.Bytes
			usage.Files++
			if usage.Files <= s.capacity.Files && usage.Bytes <= s.capacity.Bytes {
				entries[file.ID] = &artifactEntry{usage: artifactstore.Usage{Bytes: file.Bytes, Files: 1}}
			} else {
				clear(entries)
			}
		}
		return nil
	})
	if skipped != 0 {
		s.logger.WarnContext(ctx, "artifact inventory skipped unsafe or unrecognized entries", "component", "artifact_store", "event", "artifact_inventory_skipped", "skipped", skipped)
	}
	return usage, entries, removed, err
}

func removeRecovered(ctx context.Context, files artifactFiles, id string) error {
	for attempt := 0; attempt < constants.MaintenanceFailureLimit; attempt++ {
		err := files.RemoveFiles(ctx, id)
		if err == nil {
			return nil
		}
		if !errors.Is(err, xerror.ErrArtifactBusy) || attempt == constants.MaintenanceFailureLimit-1 {
			return err
		}
		timer := time.NewTimer(constants.MaintenanceRetryInterval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
	return xerror.ErrExecutionPersistence
}
