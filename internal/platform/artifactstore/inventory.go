package artifactstore

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"

	"github.com/A2MaTex/a2matex-runtime/internal/execution"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
	xerror "github.com/A2MaTex/a2matex-runtime/pkg/x-error"
)

type FileEntry struct {
	ID        string
	Temporary bool
	Bytes     int64
}

type Usage struct {
	Bytes int64
	Files int
}

func entryName(id string, temporary bool) string {
	if temporary {
		return tempPrefix + id + tempSuffix
	}
	return execution.ArtifactFileKey(id)
}

// Scan uses a fresh checked directory handle on every pass, including after an
// earlier pass reached EOF. The callback never receives unsafe/external entries.
func (s *Store) Scan(ctx context.Context, visit func([]FileEntry) error) (int, error) {
	dir, err := scanDirectory(s.dir)
	if err != nil {
		return 0, failure("open_artifact_inventory")
	}
	defer dir.Close()
	skipped := 0
	for {
		if err := ctx.Err(); err != nil {
			return skipped, err
		}
		names, readErr := dir.Readdirnames(constants.ArtifactEvictionBatch)
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			return skipped, failure("scan_artifact_inventory")
		}
		batch := make([]FileEntry, 0, len(names))
		for _, name := range names {
			id, final := strings.CutSuffix(name, ".png")
			if !final {
				var prefix, suffix bool
				id, prefix = strings.CutPrefix(name, tempPrefix)
				id, suffix = strings.CutSuffix(id, tempSuffix)
				if !prefix || !suffix {
					skipped++
					continue
				}
			}
			if !execution.ValidID(id) {
				skipped++
				continue
			}
			file, err := openEntry(s.dir, name)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if errors.Is(err, errUnsafeEntry) {
				skipped++
				continue
			}
			if err != nil {
				return skipped, fileFailure("inspect_artifact_inventory", err)
			}
			info, statErr := file.Stat()
			closeErr := file.Close()
			if statErr != nil || closeErr != nil {
				return skipped, failure("inspect_artifact_inventory")
			}
			batch = append(batch, FileEntry{ID: id, Temporary: !final, Bytes: info.Size()})
		}
		if len(batch) > 0 {
			if err := visit(batch); err != nil {
				return skipped, err
			}
		}
		if errors.Is(readErr, io.EOF) {
			return skipped, nil
		}
	}
}

// Usage checks both possible owned names. Absence is confirmed explicitly;
// unsafe or uninspectable files never silently free their reservation.
func (s *Store) Usage(ctx context.Context, id string) (Usage, error) {
	if !execution.ValidID(id) {
		return Usage{}, xerror.ErrExecutionInvalidInput
	}
	var usage Usage
	for _, temporary := range []bool{false, true} {
		if err := ctx.Err(); err != nil {
			return Usage{}, err
		}
		f, err := openEntry(s.dir, entryName(id, temporary))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return Usage{}, fileFailure("inspect_artifact_usage", err)
		}
		info, statErr := f.Stat()
		closeErr := f.Close()
		if statErr != nil || closeErr != nil {
			return Usage{}, failure("inspect_artifact_usage")
		}
		usage.Files++
		usage.Bytes += info.Size()
	}
	return usage, nil
}

func (s *Store) RemoveFiles(ctx context.Context, id string) error {
	if !execution.ValidID(id) {
		return xerror.ErrExecutionInvalidInput
	}
	for _, temporary := range []bool{true, false} {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := removeEntry(s.dir, entryName(id, temporary)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fileFailure("remove_artifact_file", err)
		}
	}
	return nil
}

func (s *Store) RemoveTemporary(ctx context.Context, id string) error {
	if !execution.ValidID(id) {
		return xerror.ErrExecutionInvalidInput
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := removeEntry(s.dir, entryName(id, true)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fileFailure("remove_artifact_temp", err)
	}
	return nil
}

func fileFailure(operation string, cause error) error {
	err := error(xerror.ErrExecutionPersistence)
	if isFileBusy(cause) {
		err = errors.Join(err, xerror.ErrArtifactBusy)
	}
	return xerror.WithOperation(operation, err)
}
