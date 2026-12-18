package repositories

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/A2MaTex/a2matex-runtime/internal/execution"
	"github.com/A2MaTex/a2matex-runtime/internal/services"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
	xerror "github.com/A2MaTex/a2matex-runtime/pkg/x-error"
)

const reportSchema = `[{"name":"Result","type":"string"},{"name":"Count","type":"number"},{"name":"OK","type":"boolean"}]`
const reportValues = `{"Result":"PRIVATE Việt 📷","Count":0,"OK":false}`

func TestReportPagePaginationAndKindIsolation(t *testing.T) {
	repo := recoveryFixture(t)
	a := testAdmission(0)
	a.Devices = make([]execution.AdmissionDevice, 128)
	for i := range a.Devices {
		a.Devices[i] = execution.AdmissionDevice{DeviceExecutionID: testExecutionID(200 + i), ADBSerial: fmt.Sprintf("device-%03d", i), EntryNodeID: "start_01"}
	}
	if _, err := repo.Admit(t.Context(), a); err != nil {
		t.Fatal(err)
	}
	s := services.NewReportService(repo)
	q := execution.ReportQuery{RunGroupID: a.RunGroupID, Kind: constants.ExecutionKindDevelopment, AfterOrdinal: -1, Limit: 100}
	page, err := s.Reports(t.Context(), q)
	if err != nil || len(page.Devices) != 100 || len(page.Columns) != 0 || page.NextAfterOrdinal == nil || *page.NextAfterOrdinal != 99 {
		t.Fatal(page.NextAfterOrdinal, err)
	}
	for i, row := range page.Devices {
		if row.DeviceExecutionID != a.Devices[i].DeviceExecutionID || row.Report != nil {
			t.Fatal("order/no report")
		}
	}
	q.AfterOrdinal = *page.NextAfterOrdinal
	page, err = s.Reports(t.Context(), q)
	if err != nil || len(page.Devices) != 28 || page.NextAfterOrdinal != nil || page.Devices[0].DeviceExecutionID != a.Devices[100].DeviceExecutionID {
		t.Fatal(page.NextAfterOrdinal, err)
	}
	q.Limit = 28
	page, err = s.Reports(t.Context(), q)
	if err != nil || len(page.Devices) != 28 || page.NextAfterOrdinal != nil {
		t.Fatal("exact full final page", err)
	}
	q.Limit = 1
	q.AfterOrdinal = 0
	page, err = s.Reports(t.Context(), q)
	if err != nil || page.Devices[0].DeviceExecutionID != a.Devices[1].DeviceExecutionID {
		t.Fatal("explicit ordinal zero", err)
	}
	q.AfterOrdinal = math.MaxInt64
	page, err = s.Reports(t.Context(), q)
	if err != nil || page.Devices == nil || len(page.Devices) != 0 || page.Columns == nil || page.NextAfterOrdinal != nil {
		t.Fatal("empty page", err)
	}
	q.Kind = constants.ExecutionKindProduct
	if _, err := s.Reports(t.Context(), q); !errors.Is(err, xerror.ErrExecutionNotFound) {
		t.Fatal("wrong-kind disclosure", err)
	}
	q.Kind = constants.ExecutionKindDevelopment
	q.RunGroupID = testExecutionID(900)
	if _, err := s.Reports(t.Context(), q); !errors.Is(err, xerror.ErrExecutionNotFound) {
		t.Fatal("missing group", err)
	}
	q.RunGroupID = a.RunGroupID
	for _, limit := range []int{0, 101} {
		q.Limit = limit
		if _, err := repo.ReadReportPage(t.Context(), q); !errors.Is(err, xerror.ErrExecutionInvalidInput) {
			t.Fatal(err)
		}
	}
}

func TestReportPageSelectedValidationAndConcurrentCommit(t *testing.T) {
	repo, cp, a := reportCheckpointFixture(t)
	begin := beginFixture(a, 0, 50)
	if _, err := cp.BeginAttempt(t.Context(), begin); err != nil {
		t.Fatal(err)
	}
	requireReportFinish(t, cp, reportFinish(begin))
	s := services.NewReportService(repo)
	q := execution.ReportQuery{RunGroupID: a.RunGroupID, Kind: constants.ExecutionKindDevelopment, AfterOrdinal: -1, Limit: 1}
	// The malformed second report is not part of the first returned page.
	_, err := repo.store.DB().Exec(`UPDATE device_executions SET report_values_json='{"Result":null,"Count":0,"OK":false}',report_sequence=1,report_updated_at=created_at WHERE id=?`, a.Devices[1].DeviceExecutionID)
	if err != nil {
		t.Fatal(err)
	}
	if page, err := s.Reports(t.Context(), q); err != nil || page.Devices[0].Report == nil || *page.NextAfterOrdinal != 0 {
		t.Fatal(err)
	}
	q.AfterOrdinal = 0
	if _, err := s.Reports(t.Context(), q); !errors.Is(err, xerror.ErrExecutionPersistence) {
		t.Fatal("corrupt selected report accepted", err)
	}
	q.AfterOrdinal = -1
	done := make(chan error, 1)
	go func() {
		for i := range 20 {
			status := constants.ExecutionRunning
			count := 0
			if i%2 == 0 {
				status = constants.ExecutionPaused
				count = 1
			}
			err := repo.WithWriteTx(t.Context(), func(tx Tx) error {
				if _, err := tx.ExecContext(t.Context(), "UPDATE run_groups SET status=? WHERE id=?", status, a.RunGroupID); err != nil {
					return err
				}
				_, err := tx.ExecContext(t.Context(), "UPDATE device_executions SET status=?,report_values_json=? WHERE id=?", status, fmt.Sprintf(`{"Result":"PRIVATE Việt 📷","Count":%d,"OK":false}`, count), a.Devices[0].DeviceExecutionID)
				return err
			})
			if err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}()
	for range 20 {
		page, err := s.Reports(t.Context(), q)
		if err != nil {
			t.Fatal(err)
		}
		var values struct{ Count int }
		if err := json.Unmarshal(page.Devices[0].Report.Values, &values); err != nil {
			t.Fatal(err)
		}
		want := 0
		if page.Status == constants.ExecutionPaused {
			want = 1
		}
		if page.Status != page.Devices[0].Status || values.Count != want {
			t.Fatal("torn report page", page.Status, values)
		}
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func reportCheckpointFixture(t *testing.T) (*ExecutionRepository, *services.CheckpointService, execution.Admission) {
	t.Helper()
	repo := recoveryFixture(t)
	a := testAdmission(0)
	a.ReportSchema = json.RawMessage(reportSchema)
	result, err := repo.Admit(t.Context(), a)
	if err != nil || !bytes.Equal(result.ReportSchema, a.ReportSchema) {
		t.Fatal(result, err)
	}
	s := services.NewCheckpointService(repo, nil)
	t.Cleanup(func() { _ = s.Shutdown(context.Background()) })
	return repo, s, a
}
func reportFinish(begin execution.BeginAttemptRequest) execution.FinishAttemptRequest {
	r := finishFixture(begin)
	r.NodeType = constants.SaveReportNodeType
	r.NextNodeID = "switch"
	r.Report = &execution.ReportWrite{Values: json.RawMessage(reportValues)}
	return r
}
func storedReport(t *testing.T, repo *ExecutionRepository, ref execution.AttemptRef) execution.ReportState {
	t.Helper()
	var state execution.ReportState
	err := repo.withReadTx(t.Context(), func(tx Tx) error { var err error; state, err = tx.ReportState(t.Context(), ref); return err })
	if err != nil {
		t.Fatal(err)
	}
	return state
}
func requireReportFinish(t *testing.T, s *services.CheckpointService, r execution.FinishAttemptRequest) execution.CheckpointResult {
	t.Helper()
	got, err := s.FinishAttempt(t.Context(), r)
	if err != nil || got.Disposition != constants.CheckpointCommitted {
		t.Fatal(got, err)
	}
	return got
}

func TestDeviceReportReplacementDurabilityAndPrivacy(t *testing.T) {
	repo, s, a := reportCheckpointFixture(t)
	first := beginFixture(a, 0, 50)
	if _, err := s.BeginAttempt(t.Context(), first); err != nil {
		t.Fatal(err)
	}
	finish := reportFinish(first)
	requireReportFinish(t, s, finish)
	saved := storedReport(t, repo, first.AttemptRef)
	if saved.Report == nil || saved.Report.Sequence != 1 || saved.Report.UpdatedAt != finish.Now.UnixMilli() {
		t.Fatal(saved)
	}
	if storedReport(t, repo, beginFixture(a, 1, 60).AttemptRef).Report != nil {
		t.Fatal("device isolation")
	}
	// A controlled loop returns through another node, never a self-edge.
	switchBegin := first
	switchBegin.NodeID = "switch"
	switchBegin.AttemptID = testExecutionID(51)
	switchBegin.ExpectedDeviceStatus = constants.ExecutionRunning
	switchBegin.ExpectedSequence = 1
	switchBegin.Now = finish.Now.Add(time.Second)
	if _, err := s.BeginAttempt(t.Context(), switchBegin); err != nil {
		t.Fatal(err)
	}
	switchFinish := finishFixture(switchBegin)
	switchFinish.NextNodeID = first.NodeID
	requireReportFinish(t, s, switchFinish)
	next := first
	next.AttemptID = testExecutionID(52)
	next.ExpectedDeviceStatus = constants.ExecutionRunning
	next.ExpectedSequence = 2
	next.Now = switchFinish.Now.Add(time.Second)
	if _, err := s.BeginAttempt(t.Context(), next); err != nil {
		t.Fatal(err)
	}
	latest := reportFinish(next)
	requireReportFinish(t, s, latest)
	current := storedReport(t, repo, next.AttemptRef)
	if current.Report.Sequence != 3 || current.Report.UpdatedAt != latest.Now.UnixMilli() || !bytes.Equal(current.Report.Values, saved.Report.Values) {
		t.Fatal("identical-value replacement", current)
	}
	finish.Report.Values = json.RawMessage(`{"Result":null}`)
	if got, err := s.FinishAttempt(t.Context(), finish); err != nil || got.Disposition != constants.CheckpointAlreadyFinalized {
		t.Fatal(got, err)
	}
	if storedReport(t, repo, next.AttemptRef).Report.Sequence != 3 {
		t.Fatal("late duplicate overwrote latest report")
	}
	wrong := latest
	wrong.RunGroupID = testExecutionID(999)
	if got, err := s.FinishAttempt(t.Context(), wrong); err != nil || got.Disposition != constants.CheckpointStale {
		t.Fatal(got, err)
	}
	second := beginFixture(a, 1, 60)
	if _, err := s.BeginAttempt(t.Context(), second); err != nil {
		t.Fatal(err)
	}
	secondFinish := reportFinish(second)
	secondFinish.NextNodeID = ""
	secondFinish.Report = &execution.ReportWrite{Values: json.RawMessage(`{"Result":"second","Count":1,"OK":true}`)}
	requireReportFinish(t, s, secondFinish)
	if storedReport(t, repo, second.AttemptRef).Report.Sequence != 1 || storedReport(t, repo, next.AttemptRef).Report.Sequence != 3 {
		t.Fatal("device reports mixed")
	}
	// Repeated saves replace the same columns; no per-visit report rows accumulate.
	for visit := range 12 {
		switchBegin = next
		switchBegin.NodeID, switchBegin.AttemptID = "switch", testExecutionID(100+2*visit)
		switchBegin.ExpectedSequence = current.Report.Sequence
		switchBegin.Now = latest.Now.Add(time.Millisecond)
		if _, err := s.BeginAttempt(t.Context(), switchBegin); err != nil {
			t.Fatal(err)
		}
		switchFinish = finishFixture(switchBegin)
		switchFinish.NextNodeID = first.NodeID
		requireReportFinish(t, s, switchFinish)
		next.AttemptID, next.ExpectedSequence = testExecutionID(101+2*visit), current.Report.Sequence+1
		next.Now = switchFinish.Now.Add(time.Millisecond)
		if _, err := s.BeginAttempt(t.Context(), next); err != nil {
			t.Fatal(err)
		}
		latest = reportFinish(next)
		requireReportFinish(t, s, latest)
		current = storedReport(t, repo, next.AttemptRef)
	}
	// Advance beyond the saving attempt so retention can prune even that row.
	tail := next
	tail.NodeID, tail.AttemptID = "switch", testExecutionID(200)
	tail.ExpectedSequence, tail.Now = current.Report.Sequence, latest.Now.Add(time.Millisecond)
	if _, err := s.BeginAttempt(t.Context(), tail); err != nil {
		t.Fatal(err)
	}
	tailFinish := finishFixture(tail)
	tailFinish.NextNodeID = "end"
	requireReportFinish(t, s, tailFinish)
	// Stop after a committed save; cancellation must retain both reports.
	cancelRemaining(t, s)
	snap, err := repo.SnapshotByID(t.Context(), a.RunGroupID)
	if err != nil {
		t.Fatal(err)
	}
	events, err := repo.ReplayEvents(t.Context(), 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	attempts, err := repo.Attempts(t.Context(), first.DeviceExecutionID, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range []any{snap, events, attempts, latest, latest.Report} {
		// The explicit private stage should also be safe to marshal accidentally.
		raw, err := json.Marshal(v)
		if err != nil || strings.Contains(string(raw), "PRIVATE") {
			t.Fatal("report leaked", err)
		}
	}
	for {
		removed, err := repo.PruneEvents(t.Context(), 1, constants.EventPruneBatchSize)
		if err != nil {
			t.Fatal(err)
		}
		if removed == 0 {
			break
		}
	}
	if _, err := repo.PruneAttempts(t.Context(), execution.AttemptSweepPosition{}); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := repo.store.DB().QueryRow(`SELECT count(*) FROM node_attempts WHERE id=?`, first.AttemptID).Scan(&count); err != nil || count != 0 {
		t.Fatal("attempt remained pinned", count, err)
	}
	if err := repo.store.DB().QueryRow(`SELECT count(*) FROM node_attempts WHERE id=?`, next.AttemptID).Scan(&count); err != nil || count != 0 {
		t.Fatal("latest report retained its pruned attempt", count, err)
	}
	repo = restartRecoveryStore(t, repo)
	if err := recoverStartup(t, repo); err != nil {
		t.Fatal(err)
	}
	after := storedReport(t, repo, next.AttemptRef)
	if after.Report.Sequence != current.Report.Sequence || !bytes.Equal(after.Report.Values, current.Report.Values) {
		t.Fatal("reopen/pruning lost report")
	}
	public, err := services.NewReportService(repo).Reports(t.Context(), execution.ReportQuery{RunGroupID: a.RunGroupID, Kind: constants.ExecutionKindDevelopment, AfterOrdinal: -1, Limit: 20})
	if err != nil || public.Status != constants.ExecutionCancelled || len(public.Devices) != 2 || public.Devices[0].Report == nil || !bytes.Equal(public.Devices[0].Report.Values, current.Report.Values) {
		t.Fatal("historical report read after cancellation/prune/reopen", err)
	}
	if err := repo.store.DB().QueryRow(`SELECT count(*) FROM device_executions WHERE report_values_json IS NOT NULL`).Scan(&count); err != nil || count != 2 {
		t.Fatal("report history grew", count, err)
	}
}

type reportReadbackFault struct {
	*unconfirmedCheckpointRepo
	mutate  func(*execution.ReportState)
	readErr error
	reads   int
}

func (r *reportReadbackFault) ReadReportCheckpoint(ctx context.Context, ref execution.AttemptRef) (execution.CheckpointState, int64, error) {
	r.reads++
	if r.readErr != nil {
		return execution.CheckpointState{}, 0, r.readErr
	}
	state, watermark, err := r.ExecutionRepository.ReadReportCheckpoint(ctx, ref)
	if err == nil && r.mutate != nil {
		r.mutate(state.Report)
	}
	return state, watermark, err
}
func TestReportCommitAtomicityAndExactReadback(t *testing.T) {
	for _, mode := range []string{"commit", "rollback", "schema", "values", "sequence", "time", "read error"} {
		t.Run(mode, func(t *testing.T) {
			repo, s, a := reportCheckpointFixture(t)
			begin := beginFixture(a, 0, 50)
			if _, err := s.BeginAttempt(t.Context(), begin); err != nil {
				t.Fatal(err)
			}
			fault := &reportReadbackFault{unconfirmedCheckpointRepo: &unconfirmedCheckpointRepo{ExecutionRepository: repo, commit: mode != "rollback"}}
			switch mode {
			case "schema":
				fault.mutate = func(s *execution.ReportState) { s.Schema = json.RawMessage(`[]`) }
			case "values":
				fault.mutate = func(s *execution.ReportState) { s.Report.Values = json.RawMessage(`{}`) }
			case "sequence":
				fault.mutate = func(s *execution.ReportState) { s.Report.Sequence++ }
			case "time":
				fault.mutate = func(s *execution.ReportState) { s.Report.UpdatedAt++ }
			case "read error":
				fault.readErr = context.DeadlineExceeded
			}
			service := services.NewCheckpointService(fault, nil)
			defer service.Shutdown(t.Context())
			wake := repo.EventWakeup()
			result, err := service.FinishAttempt(t.Context(), reportFinish(begin))
			if mode == "commit" {
				if err != nil || result.Disposition != constants.CheckpointCommitted {
					t.Fatal(result, err)
				}
				select {
				case <-wake:
				default:
					t.Fatal("confirmed report did not publish")
				}
			} else if !errors.Is(err, xerror.ErrCheckpointFatal) {
				t.Fatal(mode, result, err)
			}
			if fault.reads != 1 || fault.readbacks != 0 {
				t.Fatal("wrong read-back path", fault.reads, fault.readbacks)
			}
			state := storedReport(t, repo, begin.AttemptRef)
			if mode == "rollback" {
				if state.Report != nil {
					t.Fatal("rolled back report persisted")
				}
				assertNoCheckpointWakeup(t, wake)
				rows, err := repo.Attempts(t.Context(), begin.DeviceExecutionID, 0, 0)
				if err != nil || rows.Attempts[0].Status != constants.ExecutionRunning {
					t.Fatal(rows, err)
				}
			} else if state.Report == nil || state.Report.Sequence != 1 {
				t.Fatal("committed evidence was compensated away")
			}
		})
	}
}

func TestReportFailureControlsAndCrash(t *testing.T) {
	for _, mode := range []string{"invalid stage", "wrong node", "failed stage", "rollback", "cancel before", "expired checkpoint", "missing schema", "malformed Unicode key", "crash after"} {
		t.Run(mode, func(t *testing.T) {
			repo, s, a := reportCheckpointFixture(t)
			begin := beginFixture(a, 0, 50)
			if _, err := s.BeginAttempt(t.Context(), begin); err != nil {
				t.Fatal(err)
			}
			finish := reportFinish(begin)
			switch mode {
			case "invalid stage":
				finish.Report.Values = json.RawMessage(`{"Result":"PRIVATE"}`)
			case "wrong node":
				finish.NodeType = "android.tap"
			case "failed stage":
				finish.Status = constants.ExecutionFailed
			case "rollback":
				injectCheckpointFault(t, repo, "BEFORE INSERT ON execution_events")
			case "cancel before":
				cancelRemaining(t, s)
			case "malformed Unicode key":
				if _, err := repo.store.DB().Exec(`UPDATE run_groups SET report_schema_json='[{"name":"�","type":"string"},{"name":"Count","type":"number"},{"name":"OK","type":"boolean"}]'`); err != nil {
					t.Fatal(err)
				}
				finish.Report.Values = json.RawMessage(`{"\ud800":"PRIVATE","Count":0,"OK":false}`)
			case "missing schema":
				if _, err := repo.store.DB().Exec(`UPDATE run_groups SET report_schema_json=NULL`); err != nil {
					t.Fatal(err)
				}
			case "expired checkpoint":
				finish.ShutdownDeadline = time.Now().Add(-time.Second)
			}
			got, err := s.FinishAttempt(t.Context(), finish)
			switch mode {
			case "crash after":
				if err != nil || got.Disposition != constants.CheckpointCommitted {
					t.Fatal(got, err)
				}
				repo = restartRecoveryStore(t, repo)
				if err := recoverStartup(t, repo); err != nil {
					t.Fatal(err)
				}
				if storedReport(t, repo, begin.AttemptRef).Report == nil {
					t.Fatal("crash recovery lost report")
				}
				snap, err := repo.SnapshotByID(t.Context(), a.RunGroupID)
				if err != nil || snap.RunGroup.Status != constants.ExecutionInterrupted {
					t.Fatal(snap, err)
				}
			case "cancel before":
				if err != nil || got.Disposition != constants.CheckpointAlreadyFinalized {
					t.Fatal(got, err)
				}
			case "wrong node", "failed stage":
				if !errors.Is(err, xerror.ErrExecutionInvalidInput) {
					t.Fatal(err)
				}
			default:
				if !errors.Is(err, xerror.ErrCheckpointFatal) {
					t.Fatal(err)
				}
			}
			if mode != "crash after" && storedReport(t, repo, begin.AttemptRef).Report != nil {
				t.Fatal("unsuccessful report persisted")
			}
		})
	}
}

type countedReportTx struct {
	execution.CheckpointTx
	calls *int
}

func (tx countedReportTx) ReportState(ctx context.Context, ref execution.AttemptRef) (execution.ReportState, error) {
	*tx.calls++
	return tx.CheckpointTx.ReportState(ctx, ref)
}

type countedReportRepository struct {
	*ExecutionRepository
	calls int
}

func (r *countedReportRepository) WithCheckpointTx(ctx context.Context, fn func(execution.CheckpointTx) error) error {
	return r.ExecutionRepository.WithCheckpointTx(ctx, func(tx execution.CheckpointTx) error { return fn(countedReportTx{CheckpointTx: tx, calls: &r.calls}) })
}
func TestOrdinaryCheckpointDoesNotLoadReports(t *testing.T) {
	repo, initial, a := reportCheckpointFixture(t)
	counted := &countedReportRepository{ExecutionRepository: repo}
	service := services.NewCheckpointService(counted, nil)
	defer service.Shutdown(t.Context())
	begin := beginFixture(a, 0, 50)
	if _, err := initial.BeginAttempt(t.Context(), begin); err != nil {
		t.Fatal(err)
	}
	if err := repo.WithWriteTx(t.Context(), func(tx Tx) error {
		return tx.ReplaceDeviceReport(t.Context(), begin.AttemptRef, execution.DeviceReport{Values: json.RawMessage(reportValues), Sequence: 1, UpdatedAt: begin.Now.UnixMilli()})
	}); !errors.Is(err, xerror.ErrExecutionStaleState) {
		t.Fatal("report written before successful attempt", err)
	}
	finish := finishFixture(begin)
	finish.NextNodeID = "next"
	requireReportFinish(t, service, finish)
	if counted.calls != 0 {
		t.Fatal("ordinary finish read report payload", counted.calls)
	}
}

func TestReportAdmissionStoredConfirmation(t *testing.T) {
	for _, product := range []bool{false, true} {
		t.Run(map[bool]string{false: "Development", true: "Product"}[product], func(t *testing.T) {
			repo := recoveryFixture(t)
			a := testAdmission(0)
			if product {
				a = productAdmission()
			}
			a.ReportSchema = json.RawMessage(reportSchema)
			if _, err := repo.store.DB().Exec(`CREATE TRIGGER corrupt_report_schema AFTER INSERT ON run_groups BEGIN UPDATE run_groups SET report_schema_json='[]' WHERE id=NEW.id; END`); err != nil {
				t.Fatal(err)
			}
			if _, err := repo.Admit(t.Context(), a); !errors.Is(err, xerror.ErrExecutionPersistence) {
				t.Fatal("unconfirmed schema accepted", err)
			}
			var rows int
			if err := repo.store.DB().QueryRow(`SELECT (SELECT count(*) FROM run_groups)+(SELECT count(*) FROM execution_events)`).Scan(&rows); err != nil || rows != 0 {
				t.Fatal("schema mismatch escaped rollback", rows, err)
			}
			if _, err := repo.store.DB().Exec(`DROP TRIGGER corrupt_report_schema`); err != nil {
				t.Fatal(err)
			}
			got, err := repo.Admit(t.Context(), a)
			if err != nil || got.Disposition != constants.AdmissionCreated || !bytes.Equal(got.ReportSchema, a.ReportSchema) {
				t.Fatal(got, err)
			}
			ref := execution.AttemptRef{RunGroupID: a.RunGroupID, DeviceExecutionID: a.Devices[0].DeviceExecutionID}
			a.ReportSchema = json.RawMessage(`bad`)
			replay, err := repo.Admit(t.Context(), a)
			if err != nil || replay.Disposition != constants.AdmissionExisting || replay.ReportSchema != nil || string(storedReport(t, repo, ref).Schema) != reportSchema {
				t.Fatal("replay mutated/revalidated report schema", replay, err)
			}
		})
	}
}

func TestReportRollbackRetainsPreviousSnapshot(t *testing.T) {
	repo, s, a := reportCheckpointFixture(t)
	first := beginFixture(a, 0, 50)
	if _, err := s.BeginAttempt(t.Context(), first); err != nil {
		t.Fatal(err)
	}
	save := reportFinish(first)
	save.NextNodeID = "another_report"
	requireReportFinish(t, s, save)
	before := storedReport(t, repo, first.AttemptRef)
	second := first
	second.NodeID = save.NextNodeID
	second.AttemptID = testExecutionID(51)
	second.ExpectedDeviceStatus = constants.ExecutionRunning
	second.ExpectedSequence = 1
	second.Now = save.Now.Add(time.Second)
	if _, err := s.BeginAttempt(t.Context(), second); err != nil {
		t.Fatal(err)
	}
	finish := reportFinish(second)
	finish.Report.Values = json.RawMessage(`{"Result":"changed","Count":2,"OK":true}`)
	injectCheckpointFault(t, repo, "BEFORE INSERT ON execution_events")
	if _, err := s.FinishAttempt(t.Context(), finish); !errors.Is(err, xerror.ErrCheckpointFatal) {
		t.Fatal(err)
	}
	after := storedReport(t, repo, first.AttemptRef)
	if after.Report.Sequence != before.Report.Sequence || after.Report.UpdatedAt != before.Report.UpdatedAt || !bytes.Equal(after.Report.Values, before.Report.Values) {
		t.Fatal("rollback lost previous report")
	}
	page, err := services.NewReportService(repo).Reports(t.Context(), execution.ReportQuery{RunGroupID: a.RunGroupID, Kind: constants.ExecutionKindDevelopment, AfterOrdinal: -1, Limit: 1})
	if err != nil || page.Devices[0].Report == nil || !bytes.Equal(page.Devices[0].Report.Values, before.Report.Values) {
		t.Fatal("report read exposed rolled-back replacement", err)
	}
}
