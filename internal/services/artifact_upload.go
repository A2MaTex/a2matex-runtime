package services

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/A2MaTex/a2matex-runtime/internal/execution"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
	xerror "github.com/A2MaTex/a2matex-runtime/pkg/x-error"
)

var _ execution.ArtifactUploader = (*ArtifactService)(nil)

// AcquireUpload pins the complete scoped batch before opening files, and returns
// nothing unless every occurrence has an independent reader. It performs no HTTP IO.
func (s *ArtifactService) AcquireUpload(ctx context.Context, scope execution.ArtifactScope, ids []string) (_ execution.ArtifactUpload, err error) {
	if !scope.Valid() || len(ids) == 0 || len(ids) > constants.RuntimeIRMaxFields {
		return nil, xerror.ErrExecutionInvalidInput
	}
	unique := make([]string, 0, len(ids))
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if !execution.ValidID(id) {
			return nil, xerror.ErrExecutionInvalidInput
		}
		if !seen[id] {
			seen[id] = true
			unique = append(unique, id)
		}
	}
	if err := s.lock(ctx); err != nil {
		return nil, xerror.WithOperation("acquire_upload_artifacts", err)
	}
	metadata, err := s.repository.ArtifactsForUpload(ctx, scope, unique)
	if err != nil {
		s.unlock()
		if errors.Is(err, xerror.ErrRecoveryIntegrity) {
			return nil, s.fatal("read_upload_artifact_metadata", err)
		}
		return nil, xerror.WithOperation("read_upload_artifact_metadata", err)
	}
	var payload int64
	for _, id := range ids {
		a, ok := metadata[id]
		if !ok {
			s.unlock()
			return nil, uploadUnavailable()
		}
		e := s.entries[id]
		if !a.Valid() || a.ID != id || e == nil || e.usage.Files != 1 || e.usage.Bytes != a.ByteLength {
			s.unlock()
			return nil, s.fatal("verify_upload_artifact_accounting", xerror.ErrRecoveryIntegrity)
		}
		if e.staged || e.writing || e.removing || e.deferred || e.releaseRequested {
			s.unlock()
			return nil, uploadUnavailable()
		}
		payload += a.ByteLength
		if payload > constants.CallAPIMaxArtifactBytes {
			s.unlock()
			return nil, xerror.WithOperation("check_upload_payload_size", xerror.ErrExecutionInvalidInput)
		}
	}
	if err := ctx.Err(); err != nil {
		s.unlock()
		return nil, err
	}
	for _, id := range unique {
		s.entries[id].readers++
	}
	s.beginIO()
	files := s.files
	upload := &artifactUpload{service: s, ids: unique, payload: payload, parts: make([]execution.UploadArtifact, 0, len(ids))}
	s.unlock()
	complete := false
	defer func() {
		if !complete {
			err = errors.Join(err, upload.Close())
		}
	}()
	var failed execution.Artifact
	var readErr error
	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		a := metadata[id]
		file, openErr := files.Read(a)
		if openErr != nil {
			failed, readErr = a, openErr
			break
		}
		upload.parts = append(upload.parts, execution.UploadArtifact{
			ID: id, Filename: execution.ArtifactFileKey(id), MediaType: a.MediaType,
			ByteLength: a.ByteLength, Reader: &artifactRead{ReadCloser: file},
		})
	}
	if readErr != nil {
		// Reconcile once, outside the file-open loop, even if acquisition was cancelled.
		deadline := time.Now().Add(constants.CheckpointTimeout)
		if ownerDeadline, ok := ctx.Deadline(); ok && ownerDeadline.Before(deadline) {
			deadline = ownerDeadline
		}
		cleanup, cancel := context.WithDeadline(context.WithoutCancel(ctx), deadline)
		if lockErr := s.lock(cleanup); lockErr != nil {
			readErr = lockErr
		} else {
			readErr = s.readFailure(cleanup, failed, readErr)
			s.unlock()
		}
		cancel()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if errors.Is(readErr, xerror.ErrExecutionNotFound) {
			return nil, uploadUnavailable()
		}
		return nil, xerror.WithOperation("open_upload_artifact", readErr)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	complete = true
	return upload, nil
}

func uploadUnavailable() error {
	return xerror.WithOperation("acquire_upload_artifacts", xerror.ErrArtifactUnavailable)
}

type artifactUpload struct {
	service          *ArtifactService
	ids              []string
	parts            []execution.UploadArtifact
	payload          int64
	mu               sync.Mutex
	closed, released bool
	closeOnce        sync.Once
	closeErr         error
}

func (u *artifactUpload) Parts() []execution.UploadArtifact { return slices.Clone(u.parts) }
func (u *artifactUpload) PayloadBytes() int64               { return u.payload }

// ReleaseCommitted is a trusted checkpoint-finalizer hook. T38 must first confirm
// a complete 2xx upload and the same visit's successful checkpoint. This schedules
// maintenance only; it neither frees bytes nor repeats the remote action.
func (u *artifactUpload) ReleaseCommitted(ctx context.Context) error {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.released {
		return nil
	}
	if u.closed {
		return xerror.WithOperation("schedule_artifact_release", xerror.ErrExecutionInvalidInput)
	}
	s := u.service
	if err := s.lock(ctx); err != nil {
		return xerror.WithOperation("schedule_artifact_release", err)
	}
	defer s.unlock()
	for _, id := range u.ids {
		e := s.entries[id]
		if e == nil || e.staged || e.writing || e.removing || e.deferred || e.readers == 0 {
			return s.fatal("schedule_artifact_release", xerror.ErrRecoveryIntegrity)
		}
	}
	for _, id := range u.ids {
		s.entries[id].releaseRequested = true
	}
	u.released = true
	s.parked = false
	s.repository.NotifyMaintenance()
	return nil
}

func (u *artifactUpload) Close() error {
	u.closeOnce.Do(func() {
		u.mu.Lock()
		u.closed = true
		u.mu.Unlock()
		for _, part := range u.parts {
			u.closeErr = errors.Join(u.closeErr, part.Reader.Close())
		}
		s := u.service
		s.gate <- struct{}{} // Ownership must settle even after cancellation/shutdown.
		for _, id := range u.ids {
			s.entries[id].readers--
		}
		s.endIO()
		s.parked = false
		s.unlock()
		if u.closeErr != nil {
			u.closeErr = s.fatal("close_artifact_upload", u.closeErr)
		}
		s.repository.NotifyMaintenance()
	})
	return u.closeErr
}
