package services

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/A2MaTex/a2matex-runtime/internal/execution"
	"github.com/A2MaTex/a2matex-runtime/internal/platform/artifactstore"
	"github.com/A2MaTex/a2matex-runtime/internal/platform/sqlitestore"
	"github.com/A2MaTex/a2matex-runtime/internal/repositories"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
	xerror "github.com/A2MaTex/a2matex-runtime/pkg/x-error"
	"github.com/google/uuid"
)

type artifactFixture struct {
	db         *sqlitestore.Store
	repo       *repositories.ExecutionRepository
	store      *ArtifactService
	checkpoint *CheckpointService
	admission  execution.Admission
	sequence   int64
	png        []byte
}

func newArtifactFixture(t *testing.T, files int) *artifactFixture {
	t.Helper()
	root := t.TempDir()
	t.Setenv("XDG_STATE_HOME", root)
	t.Setenv("LOCALAPPDATA", root)
	db := sqlitestore.New()
	if err := db.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Shutdown(context.Background()) })
	f := &artifactFixture{db: db, repo: repositories.NewExecutionRepository(db)}
	f.store = NewArtifactService(db, f.repo, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if f.store.capacity.Bytes != constants.ArtifactCapacityBytes || f.store.capacity.Files != constants.ArtifactCapacityFiles {
		t.Fatal("unexpected production budgets")
	}
	var raw bytes.Buffer
	if err := png.Encode(&raw, image.NewRGBA(image.Rect(0, 0, 2, 3))); err != nil {
		t.Fatal(err)
	}
	f.png = raw.Bytes()
	// Private fixture-only budgets make exact boundaries observable with tiny
	// PNGs. There is no public/YAML retention configuration.
	f.store.capacity = artifactstore.Usage{Files: files, Bytes: int64(files * len(f.png))}
	if err := f.store.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = f.store.Shutdown(ctx)
	})
	f.checkpoint = NewCheckpointService(f.repo, f.store)
	t.Cleanup(func() { _ = f.checkpoint.Shutdown(context.Background()) })
	f.admission = execution.Admission{RequestID: uuid.NewString(), RunGroupID: uuid.NewString(), Now: time.Now(), Devices: []execution.AdmissionDevice{{DeviceExecutionID: uuid.NewString(), ADBSerial: "controlled-device", EntryNodeID: "capture-1"}}}
	if _, err := f.repo.Admit(t.Context(), f.admission); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *artifactFixture) commit(t *testing.T) execution.Artifact {
	t.Helper()
	ref := execution.AttemptRef{RunGroupID: f.admission.RunGroupID, DeviceExecutionID: f.admission.Devices[0].DeviceExecutionID, AttemptID: uuid.NewString(), NodeID: fmt.Sprintf("capture-%d", f.sequence+1)}
	status := constants.ExecutionRunning
	if f.sequence == 0 {
		status = constants.ExecutionQueued
	}
	begin := execution.BeginAttemptRequest{AttemptRef: ref, ExpectedSequence: f.sequence, ExpectedDeviceStatus: status, AttemptNumber: 1, MaxAttempts: 1, Now: time.Now()}
	if _, err := f.checkpoint.BeginAttempt(t.Context(), begin); err != nil {
		t.Fatal(err)
	}
	a, err := f.store.Stage(t.Context(), ref.AttemptID, f.png)
	if err != nil {
		t.Fatal(err)
	}
	output, _ := json.Marshal(map[string]string{"artifactId": a.ID})
	finish := execution.FinishAttemptRequest{AttemptRef: ref, NodeType: constants.ScreenshotNodeType, Status: constants.ExecutionSucceeded, Output: output, Artifact: &a, NextNodeID: fmt.Sprintf("capture-%d", f.sequence+2), Now: time.Now()}
	if _, err := f.checkpoint.FinishAttempt(t.Context(), finish); err != nil {
		t.Fatal(err)
	}
	f.sequence++
	// Make publication ordering deterministic even for millisecond ties.
	if _, err := f.db.DB().ExecContext(t.Context(), "UPDATE artifacts SET created_at=? WHERE id=?", f.sequence, a.ID); err != nil {
		t.Fatal(err)
	}
	return a
}

func TestArtifactCapacityEvictsOldestEligibleAndPinsDownloads(t *testing.T) {
	f := newArtifactFixture(t, 3)
	f.store.capacity.Bytes = constants.ArtifactCapacityBytes // Exercise the count limit independently.
	a, b, c := f.commit(t), f.commit(t), f.commit(t)
	_, first, err := f.store.Open(t.Context(), a.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	_, second, err := f.store.Open(t.Context(), b.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	d := f.commit(t)
	if _, _, err := f.store.Open(t.Context(), c.ID); !errors.Is(err, xerror.ErrExecutionNotFound) {
		t.Fatal("newest unpinned artifact should expire", err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	if err := first.Close(); err != nil {
		t.Fatal("Close must be idempotent", err)
	}
	e := f.commit(t)
	if _, _, err := f.store.Open(t.Context(), a.ID); !errors.Is(err, xerror.ErrExecutionNotFound) {
		t.Fatal("oldest released read did not expire", err)
	}
	for _, id := range []string{b.ID, d.ID, e.ID} {
		_, r, err := f.store.Open(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		r.Close()
	}
	if f.store.usage.Files != 3 || f.store.usage.Bytes != int64(3*len(f.png)) {
		t.Fatal("budget accounting", f.store.usage)
	}
	if _, err := f.repo.PruneEvents(t.Context(), 0, constants.EventPruneBatchSize); err != nil {
		t.Fatal(err)
	}
	if _, err := f.repo.PruneAttempts(t.Context(), execution.AttemptSweepPosition{}); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := f.db.DB().QueryRowContext(t.Context(), "SELECT count(*) FROM node_attempts").Scan(&count); err != nil || count != 3 {
		t.Fatal("T04 did not release expired artifact references", count, err)
	}
}

func TestArtifactAllProtectedCapacityAndMaintenanceAfterClose(t *testing.T) {
	f := newArtifactFixture(t, 1)
	f.store.capacity.Files = 5 // Exercise the byte limit independently.
	a := f.commit(t)
	_, reader, err := f.store.Open(t.Context(), a.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	if _, err := f.store.Stage(t.Context(), uuid.NewString(), f.png); !errors.Is(err, xerror.ErrArtifactCapacity) || !errors.Is(err, xerror.ErrExecutionPersistence) {
		t.Fatal("no capacity error", err)
	}
	if f.store.usage.Files != 1 || len(f.store.entries) != 1 {
		t.Fatal("capacity failure created a file", f.store.usage)
	}
	more, err := f.store.MaintainArtifacts(t.Context())
	if err != nil || more {
		t.Fatal("protected inventory should park", more, err)
	}
	reader.Close()
	if _, err := f.store.MaintainArtifacts(t.Context()); err != nil {
		t.Fatal(err)
	}
	if f.store.usage.Files != 0 {
		t.Fatal("last reader release did not permit eviction", f.store.usage)
	}
	a, err = f.store.Stage(t.Context(), uuid.NewString(), f.png)
	if err != nil {
		t.Fatal(err)
	}
	f.store.DiscardUncommitted(t.Context(), a.ID)
}

type artifactExpirationFault struct {
	execution.ArtifactRepository
	commit, readFailure bool
}

func (r *artifactExpirationFault) ExpireArtifacts(ctx context.Context, a []execution.Artifact) error {
	if !r.commit {
		return xerror.ErrExecutionPersistence
	}
	if err := r.ArtifactRepository.ExpireArtifacts(ctx, a); err != nil {
		return err
	}
	return xerror.ErrExecutionCommitUnknown
}
func (r *artifactExpirationFault) LookupArtifacts(ctx context.Context, ids []string) (map[string]execution.Artifact, error) {
	if r.readFailure {
		return nil, xerror.ErrExecutionPersistence
	}
	return r.ArtifactRepository.LookupArtifacts(ctx, ids)
}

func TestArtifactExpirationCommitFailuresNeverDeleteUnconfirmedFile(t *testing.T) {
	for _, tc := range []struct {
		name                string
		commit, readFailure bool
	}{
		{"rollback", false, false}, {"confirmed readback", true, false}, {"unresolved readback", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newArtifactFixture(t, 1)
			a := f.commit(t)
			f.store.repository = &artifactExpirationFault{ArtifactRepository: f.repo, commit: tc.commit, readFailure: tc.readFailure}
			staged, err := f.store.Stage(t.Context(), uuid.NewString(), f.png)
			_, statErr := os.Stat(filepath.Join(f.db.StateDirectory(), "artifacts", a.FileKey))
			if tc.commit && !tc.readFailure {
				if err != nil || !errors.Is(statErr, os.ErrNotExist) {
					t.Fatal("confirmed expiration did not settle", err, statErr)
				}
				f.store.DiscardUncommitted(t.Context(), staged.ID)
			} else {
				if !errors.Is(err, xerror.ErrExecutionPersistence) || statErr != nil || f.store.usage.Files != 1 {
					t.Fatal("uncertain expiration freed file/capacity", err, statErr, f.store.usage)
				}
				if tc.readFailure {
					select {
					case <-f.store.done:
						if f.store.Wait() == nil {
							t.Fatal("fatal failure hidden")
						}
					default:
						t.Fatal("unresolved metadata did not fail owner")
					}
				}
			}
		})
	}
}

type artifactCheckpointReadback struct {
	execution.CheckpointRepository
	entered, release chan struct{}
}

func (r *artifactCheckpointReadback) WithCheckpointTx(ctx context.Context, fn func(execution.CheckpointTx) error) error {
	if err := r.CheckpointRepository.WithCheckpointTx(ctx, fn); err != nil {
		return err
	}
	return xerror.ErrExecutionCommitUnknown
}
func (r *artifactCheckpointReadback) ReadCheckpoint(ctx context.Context, ref execution.AttemptRef) (execution.CheckpointState, int64, error) {
	close(r.entered)
	select {
	case <-r.release:
	case <-ctx.Done():
		return execution.CheckpointState{}, 0, ctx.Err()
	}
	return r.CheckpointRepository.ReadCheckpoint(ctx, ref)
}

func TestArtifactCheckpointReadbackProtectsStagedFileFromEviction(t *testing.T) {
	f := newArtifactFixture(t, 1)
	ref := execution.AttemptRef{RunGroupID: f.admission.RunGroupID, DeviceExecutionID: f.admission.Devices[0].DeviceExecutionID, AttemptID: uuid.NewString(), NodeID: "capture-1"}
	if _, err := f.checkpoint.BeginAttempt(t.Context(), execution.BeginAttemptRequest{AttemptRef: ref, ExpectedDeviceStatus: constants.ExecutionQueued, AttemptNumber: 1, MaxAttempts: 1, Now: time.Now()}); err != nil {
		t.Fatal(err)
	}
	a, err := f.store.Stage(t.Context(), ref.AttemptID, f.png)
	if err != nil {
		t.Fatal(err)
	}
	readback := &artifactCheckpointReadback{CheckpointRepository: f.repo, entered: make(chan struct{}), release: make(chan struct{})}
	checkpoint := NewCheckpointService(readback, f.store)
	defer checkpoint.Shutdown(context.Background())
	output, _ := json.Marshal(map[string]string{"artifactId": a.ID})
	done := make(chan error, 1)
	go func() {
		_, err := checkpoint.FinishAttempt(t.Context(), execution.FinishAttemptRequest{AttemptRef: ref, NodeType: constants.ScreenshotNodeType, Status: constants.ExecutionSucceeded, Output: output, Artifact: &a, NextNodeID: "capture-2", Now: time.Now()})
		done <- err
	}()
	select {
	case <-readback.entered:
	case <-time.After(time.Second):
		t.Fatal("readback not reached")
	}
	if _, err := f.store.Stage(t.Context(), uuid.NewString(), f.png); !errors.Is(err, xerror.ErrArtifactCapacity) {
		t.Fatal("pending checkpoint evicted", err)
	}
	if _, err := os.Stat(filepath.Join(f.db.StateDirectory(), "artifacts", a.FileKey)); err != nil {
		t.Fatal(err)
	}
	close(readback.release)
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("readback did not settle")
	}
	if f.store.entries[a.ID].staged {
		t.Fatal("confirmed commit stayed pinned")
	}
	if _, err := f.store.MaintainArtifacts(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.store.Open(t.Context(), a.ID); !errors.Is(err, xerror.ErrExecutionNotFound) {
		t.Fatal("settled artifact not evictable", err)
	}
}

func TestArtifactConcurrentReservationsAreBounded(t *testing.T) {
	f := newArtifactFixture(t, 2)
	var workers sync.WaitGroup
	staged := make(chan execution.Artifact, 20)
	errorsOut := make(chan error, 20)
	for range 20 {
		workers.Go(func() {
			a, err := f.store.Stage(t.Context(), uuid.NewString(), f.png)
			if err != nil {
				errorsOut <- err
			} else {
				staged <- a
			}
		})
	}
	workers.Wait()
	close(staged)
	close(errorsOut)
	if len(staged) != 2 || len(errorsOut) != 18 {
		t.Fatal("reservation ceiling violated", len(staged), len(errorsOut))
	}
	for err := range errorsOut {
		if !errors.Is(err, xerror.ErrArtifactCapacity) {
			t.Fatal(err)
		}
	}
	if f.store.usage.Files != 2 || f.store.usage.Bytes != int64(2*len(f.png)) {
		t.Fatal(f.store.usage)
	}
	for a := range staged {
		f.store.DiscardUncommitted(t.Context(), a.ID)
	}
	if f.store.usage.Files != 0 {
		t.Fatal("discard leaked reservation", f.store.usage)
	}
}

type artifactFileFault struct {
	artifactFiles
	writeFailure, removeFailure error
	writeEntered, writeRelease  chan struct{}
}

func (f *artifactFileFault) Write(ctx context.Context, a execution.Artifact, png []byte) error {
	if f.writeEntered != nil {
		close(f.writeEntered)
		select {
		case <-f.writeRelease:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if err := f.artifactFiles.Write(ctx, a, png); err != nil {
		return err
	}
	return f.writeFailure
}
func (f *artifactFileFault) RemoveFiles(ctx context.Context, id string) error {
	if f.removeFailure != nil {
		return f.removeFailure
	}
	return f.artifactFiles.RemoveFiles(ctx, id)
}

func TestArtifactFailedWriteAndRemovalRemainCharged(t *testing.T) {
	f := newArtifactFixture(t, 1)
	fault := &artifactFileFault{artifactFiles: f.store.files, writeFailure: xerror.ErrExecutionPersistence, removeFailure: errors.Join(xerror.ErrExecutionPersistence, xerror.ErrArtifactBusy)}
	f.store.files = fault
	if _, err := f.store.Stage(t.Context(), uuid.NewString(), f.png); !errors.Is(err, xerror.ErrExecutionPersistence) {
		t.Fatal(err)
	}
	if f.store.usage.Files != 1 || !f.store.hasDeferred() {
		t.Fatal("failed write not charged", f.store.usage)
	}
	if _, err := f.store.MaintainArtifacts(t.Context()); !errors.Is(err, xerror.ErrExecutionBusy) {
		t.Fatal("deferred busy removal not retryable", err)
	}
	if f.store.usage.Files != 1 {
		t.Fatal("failed unlink freed capacity", f.store.usage)
	}
	fault.removeFailure = nil
	if _, err := f.store.MaintainArtifacts(t.Context()); err != nil {
		t.Fatal(err)
	}
	if f.store.usage.Files != 0 || f.store.usage.Bytes != 0 {
		t.Fatal("confirmed removal did not free usage", f.store.usage)
	}
}

func TestArtifactShutdownDeadlineAndWriteOwnership(t *testing.T) {
	f := newArtifactFixture(t, 1)
	fault := &artifactFileFault{artifactFiles: f.store.files, writeEntered: make(chan struct{}), writeRelease: make(chan struct{})}
	f.store.files = fault
	done := make(chan error, 1)
	go func() { _, err := f.store.Stage(t.Context(), uuid.NewString(), f.png); done <- err }()
	select {
	case <-fault.writeEntered:
	case <-time.After(time.Second):
		t.Fatal("write never started")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if err := f.store.Shutdown(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("shutdown ignored active write", err)
	}
	close(fault.writeRelease)
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("active write lost directory")
	}
	if err := f.store.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.Stage(t.Context(), uuid.NewString(), f.png); !errors.Is(err, xerror.ErrExecutionPersistence) {
		t.Fatal("admission remained open after stop", err)
	}
}

func TestArtifactStartupTrimsInheritedStoreAndReconcilesOrphans(t *testing.T) {
	f := newArtifactFixture(t, 5)
	artifacts := make([]execution.Artifact, 5)
	for i := range artifacts {
		artifacts[i] = f.commit(t)
	}
	if err := f.store.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(f.db.StateDirectory(), "artifacts")
	orphan := uuid.NewString() + ".png"
	for _, name := range []string{orphan, ".stage-" + uuid.NewString() + ".tmp", "keep.txt"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("owned test data"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	// Known missing metadata is reconciled without changing successful output.
	if err := os.Remove(filepath.Join(dir, artifacts[4].FileKey)); err != nil {
		t.Fatal(err)
	}
	restarted := NewArtifactService(f.db, f.repo, slog.New(slog.NewTextHandler(io.Discard, nil)))
	restarted.capacity = artifactstore.Usage{Bytes: int64(2 * len(f.png)), Files: 2}
	if err := restarted.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	defer restarted.Shutdown(context.Background())
	if restarted.usage.Files != 2 || len(restarted.entries) != 2 {
		t.Fatal("oversized inventory admitted", restarted.usage)
	}
	for i, a := range artifacts {
		_, r, err := restarted.Open(t.Context(), a.ID)
		if i == 2 || i == 3 {
			if err != nil {
				t.Fatal("newest retained screenshot lost", i, err)
			}
			r.Close()
		} else if !errors.Is(err, xerror.ErrExecutionNotFound) {
			t.Fatal("expired screenshot remained", i, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, orphan)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("orphan survived", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "keep.txt")); err != nil {
		t.Fatal("unowned file removed", err)
	}
}

func TestArtifactEvictionSkipsPinnedFirstPage(t *testing.T) {
	f := newArtifactFixture(t, constants.ArtifactEvictionBatch+2)
	var readers []io.ReadCloser
	defer func() {
		for _, r := range readers {
			r.Close()
		}
	}()
	var firstEligible execution.Artifact
	for i := 0; i < constants.ArtifactEvictionBatch+2; i++ {
		a := f.commit(t)
		if i < constants.ArtifactEvictionBatch {
			_, r, err := f.store.Open(t.Context(), a.ID)
			if err != nil {
				t.Fatal(err)
			}
			readers = append(readers, r)
		} else if firstEligible.ID == "" {
			firstEligible = a
		}
	}
	f.commit(t)
	if _, _, err := f.store.Open(t.Context(), firstEligible.ID); !errors.Is(err, xerror.ErrExecutionNotFound) {
		t.Fatal("pinned first page starved later eligible files", err)
	}
	if len(f.store.entries) != constants.ArtifactEvictionBatch+2 {
		t.Fatal("retention leaked an entry", len(f.store.entries))
	}
}

func TestArtifactInternalInventoryPreservesProductPrivacyAndOwnership(t *testing.T) {
	f := newArtifactFixture(t, 1)
	a := f.commit(t)
	if _, err := f.db.DB().ExecContext(t.Context(), "UPDATE run_groups SET execution_kind='PRODUCT' WHERE id=?", f.admission.RunGroupID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.store.Open(t.Context(), a.ID); !errors.Is(err, xerror.ErrExecutionNotFound) {
		t.Fatal("Product artifact leaked through public download", err)
	}
	metadata, err := f.repo.LookupArtifacts(t.Context(), []string{a.ID})
	if err != nil || metadata[a.ID].ID != a.ID {
		t.Fatal("internal ownership hid Product file", metadata, err)
	}
	f.store.DiscardUncommitted(t.Context(), a.ID)
	if _, err := os.Stat(filepath.Join(f.db.StateDirectory(), "artifacts", a.FileKey)); err != nil {
		t.Fatal("discard deleted committed Product file", err)
	}
}

func TestArtifactCommittedEvictionFailureExpiresMetadataButKeepsCharge(t *testing.T) {
	f := newArtifactFixture(t, 1)
	a := f.commit(t)
	fault := &artifactFileFault{artifactFiles: f.store.files, removeFailure: errors.Join(xerror.ErrExecutionPersistence, xerror.ErrArtifactBusy)}
	f.store.files = fault
	if _, err := f.store.Stage(t.Context(), uuid.NewString(), f.png); !errors.Is(err, xerror.ErrArtifactBusy) {
		t.Fatal(err)
	}
	if _, err := f.repo.ArtifactByID(t.Context(), a.ID); !errors.Is(err, xerror.ErrExecutionNotFound) {
		t.Fatal("expired file advertised as available", err)
	}
	if f.store.usage.Files != 1 || f.store.usage.Bytes != int64(len(f.png)) {
		t.Fatal("unlinked-pending bytes freed early", f.store.usage)
	}
	fault.removeFailure = nil
	if _, err := f.store.MaintainArtifacts(t.Context()); err != nil {
		t.Fatal(err)
	}
	if f.store.usage.Files != 0 {
		t.Fatal("deferred file never removed", f.store.usage)
	}
}
