package services

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"sync"
	"time"

	"github.com/A2MaTex/a2matex-runtime/internal/execution"
	"github.com/A2MaTex/a2matex-runtime/internal/platform/artifactstore"
	"github.com/A2MaTex/a2matex-runtime/internal/platform/sqlitestore"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
	xerror "github.com/A2MaTex/a2matex-runtime/pkg/x-error"
)

type artifactFiles interface {
	Write(context.Context, execution.Artifact, []byte) error
	Read(execution.Artifact) (*os.File, error)
	Usage(context.Context, string) (artifactstore.Usage, error)
	RemoveFiles(context.Context, string) error
	RemoveTemporary(context.Context, string) error
	Scan(context.Context, func([]artifactstore.FileEntry) error) (int, error)
	Close() error
}

type artifactEntry struct {
	usage                               artifactstore.Usage
	staged, writing, deferred, removing bool
	releaseRequested                    bool
	readers                             int
}

// ArtifactService owns availability, bounded file accounting and live read pins.
// gate protects publication/accounting, never the duration of a file transfer.
type ArtifactService struct {
	state              *sqlitestore.Store
	repository         execution.ArtifactRepository
	logger             *slog.Logger
	gate               chan struct{}
	done               chan struct{}
	stop               sync.Once
	failure            error
	files              artifactFiles
	entries            map[string]*artifactEntry
	usage, capacity    artifactstore.Usage
	active             int
	idle               chan struct{}
	reclaiming, parked bool
	demand             int64
	after              execution.ArtifactPosition
}

func NewArtifactService(state *sqlitestore.Store, repository execution.ArtifactRepository, logger *slog.Logger) *ArtifactService {
	idle := make(chan struct{})
	close(idle)
	return &ArtifactService{state: state, repository: repository, logger: logger, gate: make(chan struct{}, 1), done: make(chan struct{}),
		entries: make(map[string]*artifactEntry), idle: idle, capacity: artifactstore.Usage{Bytes: constants.ArtifactCapacityBytes, Files: constants.ArtifactCapacityFiles}}
}

func (s *ArtifactService) Start(ctx context.Context) error {
	root := s.state.StateDirectory()
	if root == "" {
		return xerror.WithOperation("initialize_artifact_store", xerror.ErrExecutionPersistence)
	}
	files, err := artifactstore.Open(root)
	if err != nil {
		return err
	}
	if err := s.recoverArtifacts(ctx, files); err != nil {
		_ = files.Close()
		return xerror.WithOperation("recover_artifact_store", err)
	}
	s.files = files
	return nil
}

func (s *ArtifactService) Wait() error { <-s.done; return s.failure }

// Shutdown joins current writes/download handles before closing the directory.
// On deadline failure files remain recoverable; no unowned closer is spawned.
func (s *ArtifactService) Shutdown(ctx context.Context) error {
	s.stop.Do(func() { close(s.done) })
	for {
		if err := s.lockState(ctx); err != nil {
			return err
		}
		if s.active == 0 {
			var err error
			if s.files != nil {
				err = s.files.Close()
				s.files = nil
			}
			s.unlock()
			return err
		}
		idle := s.idle
		s.unlock()
		select {
		case <-idle:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (s *ArtifactService) lockState(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case s.gate <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *ArtifactService) lock(ctx context.Context) error {
	if err := s.lockState(ctx); err != nil {
		return err
	}
	select {
	case <-s.done:
		s.unlock()
		return xerror.WithOperation("access_artifact_store", xerror.ErrExecutionPersistence)
	default:
	}
	if s.files == nil {
		s.unlock()
		return xerror.WithOperation("access_artifact_store", xerror.ErrExecutionPersistence)
	}
	return nil
}

func (s *ArtifactService) unlock() { <-s.gate }
func (s *ArtifactService) beginIO() {
	if s.active == 0 {
		s.idle = make(chan struct{})
	}
	s.active++
}
func (s *ArtifactService) endIO() {
	s.active--
	if s.active == 0 {
		close(s.idle)
	}
}

func (s *ArtifactService) fatal(operation string, err error) error {
	failure := xerror.WithOperation(operation, errors.Join(xerror.ErrExecutionPersistence, err))
	s.stop.Do(func() {
		s.failure = failure
		s.logger.Error("artifact storage stopped", "component", "artifact_store", "event", "artifact_store_failed", "operation", operation, "error_code", constants.PersistenceFailed)
		close(s.done)
	})
	return failure
}

func (s *ArtifactService) fits(bytes int64) bool {
	return s.usage.Bytes <= s.capacity.Bytes-bytes && s.usage.Files < s.capacity.Files
}
func artifactCapacity(reason string) error {
	return &xerror.OperationError{Operation: "reserve_artifact_capacity", Detail: reason, Err: errors.Join(xerror.ErrExecutionPersistence, xerror.ErrArtifactCapacity)}
}

func (s *ArtifactService) Stage(ctx context.Context, attemptID string, png []byte) (execution.Artifact, error) {
	select {
	case <-s.done:
		return execution.Artifact{}, xerror.ErrExecutionPersistence
	default:
	}
	a, err := artifactstore.Prepare(ctx, attemptID, png)
	if err != nil {
		return execution.Artifact{}, err
	}
	if err := s.reserveArtifact(ctx, a); err != nil {
		return execution.Artifact{}, err
	}
	// Reservation and IO ownership keep the store alive across write/fsync.
	err = s.files.Write(ctx, a, png)
	checkCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), constants.CheckpointTimeout)
	defer cancel()
	usage, inspectErr := s.files.Usage(checkCtx, a.ID)
	// Finish ownership even after cancellation. This requires no SQL.
	s.gate <- struct{}{}
	e := s.entries[a.ID]
	e.writing = false
	if inspectErr != nil || usage.Bytes > e.usage.Bytes || usage.Files > e.usage.Files || (err == nil && (usage.Files != 1 || usage.Bytes != a.ByteLength)) {
		s.endIO()
		s.unlock()
		return execution.Artifact{}, s.fatal("reconcile_artifact_write", inspectErr)
	}
	s.updateUsage(a.ID, e, usage)
	if err != nil {
		e.staged = false
		e.deferred = true
		s.parked = false
	}
	s.endIO()
	s.unlock()
	if err != nil {
		s.repository.NotifyMaintenance()
		return execution.Artifact{}, err
	}
	return a, nil
}

// updateUsage runs under gate only after actual file state is confirmed.
func (s *ArtifactService) updateUsage(id string, e *artifactEntry, usage artifactstore.Usage) {
	s.usage.Bytes += usage.Bytes - e.usage.Bytes
	s.usage.Files += usage.Files - e.usage.Files
	e.usage = usage
	if usage.Files == 0 && e.readers == 0 {
		delete(s.entries, id)
	}
}

// Open registers the read before expiration can win. Close releases the pin.
func (s *ArtifactService) Open(ctx context.Context, id string) (execution.Artifact, io.ReadCloser, error) {
	if !execution.ValidID(id) {
		return execution.Artifact{}, nil, xerror.ErrExecutionInvalidInput
	}
	if err := s.lock(ctx); err != nil {
		return execution.Artifact{}, nil, err
	}
	defer s.unlock()
	a, err := s.repository.ArtifactByID(ctx, id)
	if err != nil {
		return execution.Artifact{}, nil, err
	}
	e := s.entries[id]
	if e != nil && e.releaseRequested {
		return execution.Artifact{}, nil, xerror.ErrExecutionNotFound
	}
	if e == nil || e.deferred || e.removing || a.ID != id {
		return execution.Artifact{}, nil, s.fatal("verify_artifact_accounting", xerror.ErrRecoveryIntegrity)
	}
	f, err := s.files.Read(a)
	if err != nil {
		return execution.Artifact{}, nil, s.readFailure(ctx, a, err)
	}
	e.readers++
	s.beginIO()
	return a, &artifactRead{ReadCloser: f, release: func(closeErr error) {
		s.gate <- struct{}{}
		e.readers--
		s.endIO()
		s.parked = false
		s.unlock()
		if closeErr != nil {
			s.fatal("close_artifact_download", closeErr)
		}
		s.repository.NotifyMaintenance()
	}}, nil
}

// readFailure runs under the gate. Read pins prevent physical removal while
// missing-file reconciliation makes stale metadata unavailable.
func (s *ArtifactService) readFailure(ctx context.Context, a execution.Artifact, err error) error {
	e := s.entries[a.ID]
	if e == nil {
		return s.fatal("verify_artifact_read_ownership", xerror.ErrRecoveryIntegrity)
	}
	if errors.Is(err, xerror.ErrExecutionNotFound) {
		if e.deferred {
			return err // Another pinned acquisition already reconciled this missing file.
		}
		if expireErr := s.expire(ctx, []execution.Artifact{a}); expireErr != nil {
			return expireErr
		}
		e.deferred = true
		s.parked = false
		s.repository.NotifyMaintenance()
	} else if errors.Is(err, xerror.ErrExecutionPersistence) {
		usage, inspectErr := s.files.Usage(ctx, a.ID)
		if inspectErr != nil || usage.Bytes > e.usage.Bytes || usage.Files > e.usage.Files {
			return s.fatal("verify_artifact_file_accounting", inspectErr)
		}
	}
	return err
}

type artifactRead struct {
	io.ReadCloser
	once    sync.Once
	err     error
	release func(error)
}

func (r *artifactRead) Close() error {
	r.once.Do(func() {
		if r.ReadCloser.Close() != nil {
			r.err = xerror.WithOperation("close_artifact_reader", xerror.ErrExecutionPersistence)
		}
		if r.release != nil {
			r.release(r.err)
		}
	})
	return r.err
}

// SettleCommitted runs inside checkpoint ownership after known commit/read-back.
func (s *ArtifactService) SettleCommitted(ctx context.Context, id string) error {
	if err := s.lock(ctx); err != nil {
		return err
	}
	defer s.unlock()
	e := s.entries[id]
	if e == nil || e.writing || e.deferred || e.removing {
		return s.fatal("settle_artifact_publication", xerror.ErrRecoveryIntegrity)
	}
	e.staged = false
	s.parked = false
	s.repository.NotifyMaintenance()
	return nil
}

// DiscardUncommitted preserves committed metadata of either execution kind.
func (s *ArtifactService) DiscardUncommitted(ctx context.Context, id string) {
	deadline := time.Now().Add(constants.CheckpointTimeout)
	if current, ok := ctx.Deadline(); ok && current.Before(deadline) {
		deadline = current
	}
	cleanupCtx, cancel := context.WithDeadline(context.WithoutCancel(ctx), deadline)
	defer cancel()
	if err := s.discardArtifact(cleanupCtx, id); err != nil {
		s.logger.ErrorContext(ctx, "artifact discard deferred", "component", "artifact_store", "event", "artifact_discard_failed", "operation", "discard_artifact_file", "error_code", constants.PersistenceFailed)
	}
}

func (s *ArtifactService) discardArtifact(ctx context.Context, id string) error {
	if err := s.lock(ctx); err != nil {
		return err
	}
	if !execution.ValidID(id) {
		s.unlock()
		return xerror.ErrExecutionInvalidInput
	}
	metadata, err := s.repository.LookupArtifacts(ctx, []string{id})
	if err != nil {
		s.unlock()
		return s.fatal("verify_artifact_discard_ownership", err)
	}
	e := s.entries[id]
	if e == nil {
		s.unlock()
		return nil
	}
	if _, ok := metadata[id]; ok {
		e.staged = false
		s.parked = false
		s.unlock()
		s.repository.NotifyMaintenance()
		return nil
	}
	if e.writing || e.readers != 0 || e.removing {
		s.unlock()
		return xerror.WithOperation("discard_owned_artifact", xerror.ErrExecutionPersistence)
	}
	e.staged = false
	e.deferred = true
	e.removing = true
	s.parked = false
	s.beginIO()
	s.unlock()
	err = s.removeOwned(ctx, []string{id})
	s.repository.NotifyMaintenance()
	return err
}
