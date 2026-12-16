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
	if result, err := f.checkpoint.BeginAttempt(t.Context(), begin); err != nil || result.Disposition != constants.CheckpointCommitted {
		t.Fatal(result, err)
	}
	a, err := f.store.Stage(t.Context(), ref.AttemptID, f.png)
	if err != nil {
		t.Fatal(err)
	}
	output, _ := json.Marshal(map[string]string{"artifactId": a.ID})
	finish := execution.FinishAttemptRequest{AttemptRef: ref, NodeType: constants.ScreenshotNodeType, Status: constants.ExecutionSucceeded, Output: output, Artifact: &a, NextNodeID: fmt.Sprintf("capture-%d", f.sequence+2), Now: time.Now()}
	if result, err := f.checkpoint.FinishAttempt(t.Context(), finish); err != nil || result.Disposition != constants.CheckpointCommitted {
		t.Fatal(result, err)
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
	expireTried         bool
}

func (r *artifactExpirationFault) ExpireArtifacts(ctx context.Context, a []execution.Artifact) error {
	r.expireTried = true
	if !r.commit {
		return xerror.ErrExecutionPersistence
	}
	if err := r.ArtifactRepository.ExpireArtifacts(ctx, a); err != nil {
		return err
	}
	return xerror.ErrExecutionCommitUnknown
}
func (r *artifactExpirationFault) LookupArtifacts(ctx context.Context, ids []string) (map[string]execution.Artifact, error) {
	if r.readFailure && r.expireTried {
		return nil, xerror.ErrExecutionPersistence
	}
	return r.ArtifactRepository.LookupArtifacts(ctx, ids)
}

type uploadRepositoryProbe struct {
	execution.ArtifactRepository
	calls int
	ids   []string
}

func (r *uploadRepositoryProbe) ArtifactsForUpload(ctx context.Context, scope execution.ArtifactScope, ids []string) (map[string]execution.Artifact, error) {
	r.calls++
	r.ids = append([]string(nil), ids...)
	return r.ArtifactRepository.ArtifactsForUpload(ctx, scope, ids)
}

type uploadFileProbe struct {
	artifactFiles
	calls, failAt    int
	opened           []*os.File
	cancel           context.CancelFunc
	entered, release chan struct{}
}

func (p *uploadFileProbe) Read(a execution.Artifact) (*os.File, error) {
	p.calls++
	if p.calls == 1 && p.entered != nil {
		close(p.entered)
		<-p.release
	}
	if p.calls == p.failAt {
		return nil, xerror.ErrExecutionNotFound
	}
	f, err := p.artifactFiles.Read(a)
	if f != nil {
		p.opened = append(p.opened, f)
	}
	if p.cancel != nil {
		p.cancel()
	}
	return f, err
}

func (f *artifactFixture) uploadScope() execution.ArtifactScope {
	return execution.ArtifactScope{RunGroupID: f.admission.RunGroupID, DeviceExecutionID: f.admission.Devices[0].DeviceExecutionID}
}

func acquireArtifactUpload(t *testing.T, f *artifactFixture, ids ...string) execution.ArtifactUpload {
	t.Helper()
	u, err := f.store.AcquireUpload(t.Context(), f.uploadScope(), ids)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = u.Close() })
	return u
}

func TestArtifactUploadScopeAndAcquisition(t *testing.T) {
	t.Run("Development Product one lookup and duplicate readers", func(t *testing.T) {
		for _, kind := range []string{"DEVELOPMENT", "PRODUCT"} {
			f := newArtifactFixture(t, 2)
			a, b := f.commit(t), f.commit(t)
			if _, err := f.db.DB().ExecContext(t.Context(), "UPDATE run_groups SET execution_kind=? WHERE id=?", kind, f.admission.RunGroupID); err != nil {
				t.Fatal(err)
			}
			probe := &uploadRepositoryProbe{ArtifactRepository: f.repo}
			f.store.repository = probe
			u := acquireArtifactUpload(t, f, a.ID, b.ID, a.ID)
			parts := u.Parts()
			if probe.calls != 1 || len(probe.ids) != 2 || len(parts) != 3 || u.PayloadBytes() != int64(3*len(f.png)) {
				t.Fatal("batch shape", probe, parts)
			}
			one := make([]byte, 1)
			if _, err := parts[0].Reader.Read(one); err != nil {
				t.Fatal(err)
			}
			data, err := io.ReadAll(parts[2].Reader)
			if err != nil || !bytes.Equal(data, f.png) {
				t.Fatal("duplicate reader shared offset", err)
			}
			if parts[0].Filename != a.ID+".png" || parts[0].MediaType != "image/png" || parts[1].ID != b.ID {
				t.Fatal(parts)
			}
			parts[0].Filename = "changed"
			if u.Parts()[0].Filename != a.ID+".png" {
				t.Fatal("mutable descriptor slice")
			}
			if kind == "PRODUCT" {
				if _, _, err := f.store.Open(t.Context(), a.ID); !errors.Is(err, xerror.ErrExecutionNotFound) {
					t.Fatal("public Product access changed", err)
				}
			}
			if err := u.Close(); err != nil {
				t.Fatal(err)
			}
		}
	})
	t.Run("wrong scope missing staged and invalid shape open nothing", func(t *testing.T) {
		f := newArtifactFixture(t, 3)
		a := f.commit(t)
		files := &uploadFileProbe{artifactFiles: f.store.files}
		f.store.files = files
		for _, scope := range []execution.ArtifactScope{{RunGroupID: uuid.NewString(), DeviceExecutionID: f.uploadScope().DeviceExecutionID}, {RunGroupID: f.uploadScope().RunGroupID, DeviceExecutionID: uuid.NewString()}} {
			if u, err := f.store.AcquireUpload(t.Context(), scope, []string{a.ID}); u != nil || !errors.Is(err, xerror.ErrArtifactUnavailable) {
				t.Fatal("foreign scope", u, err)
			}
		}
		for _, ids := range [][]string{{a.ID, uuid.NewString()}} {
			if u, err := f.store.AcquireUpload(t.Context(), f.uploadScope(), ids); u != nil || !errors.Is(err, xerror.ErrArtifactUnavailable) {
				t.Fatal(u, err)
			}
		}
		f.store.entries[a.ID].staged = true
		if _, err := f.store.AcquireUpload(t.Context(), f.uploadScope(), []string{a.ID}); !errors.Is(err, xerror.ErrArtifactUnavailable) {
			t.Fatal("unsettled publication accepted", err)
		}
		f.store.entries[a.ID].staged = false
		for _, ids := range [][]string{nil, {"invalid"}, make([]string, constants.RuntimeIRMaxFields+1)} {
			if _, err := f.store.AcquireUpload(t.Context(), f.uploadScope(), ids); !errors.Is(err, xerror.ErrExecutionInvalidInput) {
				t.Fatal(err)
			}
		}
		if files.calls != 0 || f.store.active != 0 || f.store.entries[a.ID].readers != 0 {
			t.Fatal("failed preflight acquired readers")
		}
	})
	t.Run("partial open and cancellation unwind every resource", func(t *testing.T) {
		for _, cancelRead := range []bool{false, true} {
			f := newArtifactFixture(t, 2)
			a, b := f.commit(t), f.commit(t)
			ctx, cancel := context.WithCancel(t.Context())
			probe := &uploadFileProbe{artifactFiles: f.store.files, failAt: 2}
			if cancelRead {
				probe.cancel = cancel
				probe.failAt = 0
			}
			f.store.files = probe
			u, err := f.store.AcquireUpload(ctx, f.uploadScope(), []string{a.ID, b.ID})
			cancel()
			want := xerror.ErrArtifactUnavailable
			if cancelRead {
				want = context.Canceled
			}
			if u != nil || !errors.Is(err, want) || f.store.active != 0 || f.store.entries[a.ID].readers != 0 || f.store.entries[b.ID].readers != 0 {
				t.Fatal("rollback", u, err)
			}
			for _, file := range probe.opened {
				if _, err := file.Read(make([]byte, 1)); !errors.Is(err, os.ErrClosed) {
					t.Fatal("partial reader leaked", err)
				}
			}
		}
	})
	t.Run("aggregate counts occurrences at exact and over limit", func(t *testing.T) {
		f := newArtifactFixture(t, 1)
		a := f.commit(t)
		// Sparse fixture tests transfer sizing without decoding or allocating a large PNG.
		if err := os.Truncate(filepath.Join(f.db.StateDirectory(), "artifacts", a.FileKey), constants.MaxScreenshotBytes); err != nil {
			t.Fatal(err)
		}
		if _, err := f.db.DB().ExecContext(t.Context(), "UPDATE artifacts SET byte_length=? WHERE id=?", constants.MaxScreenshotBytes, a.ID); err != nil {
			t.Fatal(err)
		}
		f.store.entries[a.ID].usage.Bytes = constants.MaxScreenshotBytes
		f.store.usage.Bytes, f.store.capacity.Bytes = constants.MaxScreenshotBytes, constants.ArtifactCapacityBytes
		probe := &uploadFileProbe{artifactFiles: f.store.files}
		f.store.files = probe
		u := acquireArtifactUpload(t, f, a.ID, a.ID, a.ID, a.ID)
		if u.PayloadBytes() != constants.CallAPIMaxArtifactBytes || f.store.entries[a.ID].readers != 1 {
			t.Fatal("duplicate payload/pin accounting")
		}
		if err := u.Close(); err != nil {
			t.Fatal(err)
		}
		before := probe.calls
		if _, err := f.store.AcquireUpload(t.Context(), f.uploadScope(), []string{a.ID, a.ID, a.ID, a.ID, a.ID}); !errors.Is(err, xerror.ErrExecutionInvalidInput) || probe.calls != before {
			t.Fatal("oversized batch opened files", err)
		}
	})
}

func TestArtifactUploadPinsAndPressure(t *testing.T) {
	f := newArtifactFixture(t, 1)
	a := f.commit(t)
	_, download, err := f.store.Open(t.Context(), a.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer download.Close()
	u := acquireArtifactUpload(t, f, a.ID, a.ID)
	other := acquireArtifactUpload(t, f, a.ID)
	for _, part := range u.Parts() {
		if err := part.Reader.Close(); err != nil {
			t.Fatal(err)
		}
		if err := part.Reader.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if f.store.entries[a.ID].readers != 3 || f.store.active != 3 {
		t.Fatal("reader Close dropped batch ownership")
	}
	if _, err := f.store.Stage(t.Context(), uuid.NewString(), f.png); !errors.Is(err, xerror.ErrArtifactCapacity) {
		t.Fatal("evicted pinned file", err)
	}
	if err := u.ReleaseCommitted(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := u.ReleaseCommitted(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.store.Open(t.Context(), a.ID); !errors.Is(err, xerror.ErrExecutionNotFound) {
		t.Fatal("new download after release", err)
	}
	if _, err := f.store.AcquireUpload(t.Context(), f.uploadScope(), []string{a.ID}); !errors.Is(err, xerror.ErrArtifactUnavailable) {
		t.Fatal(err)
	}
	if _, err := f.store.MaintainArtifacts(t.Context()); err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(other.Parts()[0].Reader)
	if err != nil || !bytes.Equal(data, f.png) {
		t.Fatal("existing batch invalidated", err)
	}
	var closers sync.WaitGroup
	for range 4 {
		closers.Add(1)
		go func() {
			defer closers.Done()
			if err := u.Close(); err != nil {
				t.Error(err)
			}
		}()
	}
	closers.Wait()
	if err := u.ReleaseCommitted(t.Context()); err != nil {
		t.Fatal("accepted duplicate is not idempotent", err)
	}
	if _, err := f.store.MaintainArtifacts(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := f.repo.ArtifactByID(t.Context(), a.ID); err != nil {
		t.Fatal("expired while another reader pinned", err)
	}
	_ = download.Close()
	_ = other.Close()
	if _, err := f.store.MaintainArtifacts(t.Context()); err != nil {
		t.Fatal(err)
	}
	if f.store.usage.Files != 0 || f.store.usage.Bytes != 0 || f.store.active != 0 {
		t.Fatal("release accounting", f.store.usage, f.store.active)
	}
	stage, err := f.store.Stage(t.Context(), uuid.NewString(), f.png)
	if err != nil {
		t.Fatal("capacity was not reusable", err)
	}
	f.store.DiscardUncommitted(t.Context(), stage.ID)
}

func TestArtifactUploadSettlementAndMaintenance(t *testing.T) {
	t.Run("explicit release after a confirmed consumer checkpoint", func(t *testing.T) {
		f := newArtifactFixture(t, 1)
		a := f.commit(t)
		u := acquireArtifactUpload(t, f, a.ID)
		ref := execution.AttemptRef{RunGroupID: f.uploadScope().RunGroupID, DeviceExecutionID: f.uploadScope().DeviceExecutionID, AttemptID: uuid.NewString(), NodeID: "capture-2"}
		if result, err := f.checkpoint.BeginAttempt(t.Context(), execution.BeginAttemptRequest{AttemptRef: ref, ExpectedDeviceStatus: constants.ExecutionRunning, ExpectedSequence: f.sequence, AttemptNumber: 1, MaxAttempts: 1, Now: time.Now()}); err != nil || result.Disposition != constants.CheckpointCommitted {
			t.Fatal(result, err)
		}
		checkpoint, err := f.checkpoint.FinishAttempt(t.Context(), execution.FinishAttemptRequest{AttemptRef: ref, NodeType: constants.CallAPINodeType, Status: constants.ExecutionSucceeded, Output: json.RawMessage(`{}`), NextNodeID: "end", Now: time.Now()})
		if err != nil || checkpoint.Disposition != constants.CheckpointCommitted {
			t.Fatal(checkpoint, err)
		}
		if err := u.ReleaseCommitted(t.Context()); err != nil {
			t.Fatal(err)
		}
		if _, err := f.repo.ArtifactByID(t.Context(), a.ID); err != nil || f.store.usage.Files != 1 {
			t.Fatal("scheduling claimed removal", err)
		}
		_ = u.Close()
		if _, err := f.store.MaintainArtifacts(t.Context()); err != nil || f.store.usage.Files != 0 {
			t.Fatal(err)
		}
	})
	t.Run("Close and failed scheduling never request deletion", func(t *testing.T) {
		f := newArtifactFixture(t, 1)
		a := f.commit(t)
		u := acquireArtifactUpload(t, f, a.ID)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if err := u.ReleaseCommitted(ctx); !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		_ = u.Close()
		if err := u.ReleaseCommitted(t.Context()); !errors.Is(err, xerror.ErrExecutionInvalidInput) {
			t.Fatal("first release accepted after Close", err)
		}
		if _, err := f.store.MaintainArtifacts(t.Context()); err != nil {
			t.Fatal(err)
		}
		if _, err := f.repo.ArtifactByID(t.Context(), a.ID); err != nil || f.store.entries[a.ID].releaseRequested {
			t.Fatal("cleanup inferred upload success", err)
		}
	})
	t.Run("zero demand parked cursor and multiple batches", func(t *testing.T) {
		f := newArtifactFixture(t, constants.ArtifactEvictionBatch+1)
		var ids []string
		for range constants.ArtifactEvictionBatch + 1 {
			ids = append(ids, f.commit(t).ID)
		}
		u := acquireArtifactUpload(t, f, ids...)
		if err := u.ReleaseCommitted(t.Context()); err != nil {
			t.Fatal(err)
		}
		_ = u.Close()
		f.store.parked, f.store.after = true, execution.ArtifactPosition{CreatedAt: time.Now().UnixMilli(), ID: uuid.NewString()}
		more, err := f.store.MaintainArtifacts(t.Context())
		if err != nil || !more || f.store.usage.Files != 1 {
			t.Fatal("first bounded batch", more, err, f.store.usage)
		}
		more, err = f.store.MaintainArtifacts(t.Context())
		if err != nil || more || f.store.usage.Files != 0 {
			t.Fatal("release work skipped", more, err, f.store.usage)
		}
	})
	t.Run("expiration rollback readback and failed unlink", func(t *testing.T) {
		for _, mode := range []string{"rollback", "readback", "unresolved", "unlink"} {
			f := newArtifactFixture(t, 1)
			a := f.commit(t)
			u := acquireArtifactUpload(t, f, a.ID)
			if err := u.ReleaseCommitted(t.Context()); err != nil {
				t.Fatal(err)
			}
			_ = u.Close()
			if mode == "unlink" {
				f.store.files = &artifactFileFault{artifactFiles: f.store.files, removeFailure: errors.Join(xerror.ErrExecutionPersistence, xerror.ErrArtifactBusy)}
			} else {
				f.store.repository = &artifactExpirationFault{ArtifactRepository: f.repo, commit: mode != "rollback", readFailure: mode == "unresolved"}
			}
			_, err := f.store.MaintainArtifacts(t.Context())
			if mode == "readback" {
				if err != nil || f.store.usage.Files != 0 {
					t.Fatal("confirmed readback", err)
				}
			} else {
				if err == nil || f.store.usage.Files != 1 {
					t.Fatal("unconfirmed removal freed capacity", err)
				}
				if _, statErr := os.Stat(filepath.Join(f.db.StateDirectory(), "artifacts", a.FileKey)); statErr != nil {
					t.Fatal("file lost", statErr)
				}
				if mode != "unresolved" {
					f.store.repository = f.repo
					if mode == "unlink" {
						f.store.files.(*artifactFileFault).removeFailure = nil
					}
					if _, err := f.store.MaintainArtifacts(t.Context()); err != nil || f.store.usage.Files != 0 {
						t.Fatal("cleanup retry", err)
					}
				}
			}
		}
	})
}

func TestArtifactUploadStreamingAndLifecycle(t *testing.T) {
	t.Run("concurrent device scopes keep independent data", func(t *testing.T) {
		f := newArtifactFixture(t, 3)
		a := f.commit(t)
		firstAdmission, firstSequence, firstPNG := f.admission, f.sequence, f.png
		scopeA := f.uploadScope()
		secondDevice := uuid.NewString()
		if _, err := f.db.DB().ExecContext(t.Context(), `INSERT INTO device_executions(id,run_group_id,adb_serial,admission_ordinal,status,next_node_id,created_at) VALUES (?,?,'second-controlled-device',1,'QUEUED','capture-1',?)`, secondDevice, f.admission.RunGroupID, time.Now().UnixMilli()); err != nil {
			t.Fatal(err)
		}
		f.admission.Devices = []execution.AdmissionDevice{{DeviceExecutionID: secondDevice, ADBSerial: "second-controlled-device", EntryNodeID: "capture-1"}}
		var imageBytes bytes.Buffer
		pixels := image.NewRGBA(image.Rect(0, 0, 2, 3))
		pixels.Pix[0] = 255
		if err := png.Encode(&imageBytes, pixels); err != nil {
			t.Fatal(err)
		}
		f.png, f.sequence = imageBytes.Bytes(), 0
		b, scopeB := f.commit(t), f.uploadScope()
		f.admission, f.sequence, f.png = firstAdmission, firstSequence, firstPNG
		var workers sync.WaitGroup
		for _, tc := range []struct {
			scope        execution.ArtifactScope
			own, foreign string
			data         []byte
		}{{scopeA, a.ID, b.ID, firstPNG}, {scopeB, b.ID, a.ID, imageBytes.Bytes()}} {
			workers.Add(1)
			go func() {
				defer workers.Done()
				u, err := f.store.AcquireUpload(t.Context(), tc.scope, []string{tc.own})
				if err != nil {
					t.Error(err)
					return
				}
				defer u.Close()
				data, err := io.ReadAll(u.Parts()[0].Reader)
				if err != nil || !bytes.Equal(data, tc.data) {
					t.Error("device data crossed scopes", err)
				}
				if foreign, err := f.store.AcquireUpload(t.Context(), tc.scope, []string{tc.foreign}); foreign != nil || !errors.Is(err, xerror.ErrArtifactUnavailable) {
					if foreign != nil {
						_ = foreign.Close()
					}
					t.Error("foreign data accessible", err)
				}
			}()
		}
		workers.Wait()
		if f.store.active != 0 {
			t.Fatal("concurrent batch ownership leaked")
		}
	})
	t.Run("stream close without releasing pin and shutdown joins", func(t *testing.T) {
		f := newArtifactFixture(t, 1)
		a := f.commit(t)
		u := acquireArtifactUpload(t, f, a.ID)
		var streamed bytes.Buffer
		if _, err := io.CopyBuffer(&streamed, u.Parts()[0].Reader, make([]byte, 32)); err != nil || !bytes.Equal(streamed.Bytes(), f.png) {
			t.Fatal("stream", err)
		}
		if err := u.Parts()[0].Reader.Close(); err != nil || f.store.active != 1 {
			t.Fatal("body Close unpinned batch", err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
		defer cancel()
		if err := f.store.Shutdown(ctx); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal("shutdown ignored upload", err)
		}
		if err := u.Close(); err != nil {
			t.Fatal(err)
		}
		if err := f.store.Shutdown(t.Context()); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("pin registered before unlocked file open", func(t *testing.T) {
		f := newArtifactFixture(t, 1)
		a := f.commit(t)
		probe := &uploadFileProbe{artifactFiles: f.store.files, entered: make(chan struct{}), release: make(chan struct{})}
		f.store.files = probe
		var releaseOnce sync.Once
		release := func() { releaseOnce.Do(func() { close(probe.release) }) }
		defer release()
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		done := make(chan error, 1)
		go func() {
			u, err := f.store.AcquireUpload(ctx, f.uploadScope(), []string{a.ID})
			if u != nil {
				err = errors.Join(err, u.Close())
			}
			done <- err
		}()
		select {
		case <-probe.entered:
		case <-ctx.Done():
			t.Fatal("open never started")
		}
		stageCtx, stop := context.WithTimeout(t.Context(), 100*time.Millisecond)
		_, stageErr := f.store.Stage(stageCtx, uuid.NewString(), f.png)
		stop()
		release()
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if !errors.Is(stageErr, xerror.ErrArtifactCapacity) {
			t.Fatal("open held gate or lost its pin", stageErr)
		}
	})
	t.Run("restart retains files when RAM release intent is lost", func(t *testing.T) {
		f := newArtifactFixture(t, 1)
		a := f.commit(t)
		u := acquireArtifactUpload(t, f, a.ID)
		if err := u.ReleaseCommitted(t.Context()); err != nil {
			t.Fatal(err)
		}
		_ = u.Close()
		if err := f.store.Shutdown(t.Context()); err != nil {
			t.Fatal(err)
		}
		restarted := NewArtifactService(f.db, f.repo, slog.New(slog.NewTextHandler(io.Discard, nil)))
		if err := restarted.Start(t.Context()); err != nil {
			t.Fatal(err)
		}
		defer restarted.Shutdown(context.Background())
		_, reader, err := restarted.Open(t.Context(), a.ID)
		if err != nil || restarted.entries[a.ID].releaseRequested {
			t.Fatal("restart invented cleanup durability", err)
		}
		_ = reader.Close()
	})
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
