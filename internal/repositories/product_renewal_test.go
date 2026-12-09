package repositories

import (
	"context"
	"errors"
	"github.com/A2MaTex/a2matex-runtime/internal/services"
	"strings"
	"testing"
	"time"

	"github.com/A2MaTex/a2matex-runtime/internal/execution"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
	xerror "github.com/A2MaTex/a2matex-runtime/pkg/x-error"
)

func TestJ13AtomicPublicationAndTerminalOrder(t *testing.T) {
	repo := executionStore(t)
	admission := productAdmission()
	if _, err := repo.Admit(t.Context(), admission); err != nil {
		t.Fatal(err)
	}
	cp := services.NewCheckpointService(repo, nil)
	defer cp.Shutdown(context.Background())
	saved, err := repo.ProductAuthorizationState(t.Context(), admission.RunGroupID)
	if err != nil {
		t.Fatal(err)
	}
	r := execution.ProductPublication{RunGroupID: admission.RunGroupID, Expected: saved.Provenance, State: "RENEWAL_REQUIRED", Reason: "SCHEDULED", Now: admission.Now.Add(time.Second)}
	ack, err := cp.PublishProductAuthorization(t.Context(), r)
	if err != nil || ack.Disposition != constants.ProductPublicationCommitted {
		t.Fatal(ack, err)
	}
	r.Reason = "ATTEMPT_BUDGET"
	ack, err = cp.PublishProductAuthorization(t.Context(), r)
	if err != nil || ack.Disposition != constants.ProductPublicationAlreadyTarget || ack.Provenance.RenewalReason != "SCHEDULED" {
		t.Fatal(ack, err)
	}
	before, err := repo.EventWatermark(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	// Existing cancellation owns the terminal state and ENDED in the same transaction.
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if _, err = cp.CancelUnfinished(ctx, execution.CancellationRequest{RunGroupID: admission.RunGroupID, Now: admission.Now.Add(2 * time.Second)}); err != nil {
		t.Fatal(err)
	}
	page, err := repo.ReplayEvents(t.Context(), before.Watermark, 0)
	if err != nil {
		t.Fatal(err)
	}
	last := page.Events[len(page.Events)-1]
	if last.Type != constants.EventAuthorizationStateChanged || !strings.Contains(string(last.Payload), `"state":"ENDED"`) || page.Events[len(page.Events)-2].Type != constants.EventRunGroupStateChanged {
		t.Fatal(page)
	}
	watermark := page.State.Watermark
	if _, err = cp.CancelUnfinished(ctx, execution.CancellationRequest{RunGroupID: admission.RunGroupID, Now: admission.Now.Add(3 * time.Second)}); err != nil {
		t.Fatal(err)
	}
	after, _ := repo.EventWatermark(t.Context())
	if after.Watermark != watermark {
		t.Fatal("duplicate terminal event")
	}
	ack, err = cp.PublishProductAuthorization(ctx, r)
	if err != nil || ack.Disposition != constants.ProductPublicationSuperseded {
		t.Fatal(ack, err)
	}
}

func TestJ13PublicationRollback(t *testing.T) {
	repo := executionStore(t)
	admission := productAdmission()
	if _, err := repo.Admit(t.Context(), admission); err != nil {
		t.Fatal(err)
	}
	cp := services.NewCheckpointService(repo, nil)
	defer cp.Shutdown(context.Background())
	saved, err := repo.ProductAuthorizationState(t.Context(), admission.RunGroupID)
	if err != nil {
		t.Fatal(err)
	}
	before, _ := repo.EventWatermark(t.Context())
	if _, err = repo.store.DB().Exec(`CREATE TRIGGER reject_authorization_event BEFORE INSERT ON execution_events WHEN NEW.event_type='AUTHORIZATION_RENEWAL_REQUIRED' BEGIN SELECT RAISE(ABORT,'controlled'); END`); err != nil {
		t.Fatal(err)
	}
	_, err = cp.PublishProductAuthorization(t.Context(), execution.ProductPublication{RunGroupID: admission.RunGroupID, Expected: saved.Provenance, State: "RENEWAL_REQUIRED", Reason: "SCHEDULED", Now: time.Now().UTC()})
	if err == nil {
		t.Fatal("failed event append committed")
	}
	current, readErr := repo.ProductAuthorizationState(t.Context(), admission.RunGroupID)
	if readErr != nil {
		t.Fatal(readErr)
	}
	after, _ := repo.EventWatermark(t.Context())
	if current.Provenance.AuthorizationState != "ACTIVE" || after != before {
		t.Fatal("non-atomic publication", current, after)
	}
}

func TestRenewalAtomicReceiptsAndCompareSwap(t *testing.T) {
	s := executionStore(t)
	a := productAdmission()
	if _, err := s.Admit(t.Context(), a); err != nil {
		t.Fatal(err)
	}
	state, err := s.ProductAuthorizationState(t.Context(), a.RunGroupID)
	if err != nil {
		t.Fatal(err)
	}
	next := state.Provenance
	next.Sequence = 2
	next.RefreshAfter = next.RefreshAfter.Add(time.Minute)
	next.ExpiresAt = next.ExpiresAt.Add(time.Minute)
	receipt := execution.ProductMutation{RequestID: testExecutionID(80), Operation: constants.ProductMutationRenew, RunGroupID: a.RunGroupID, RuntimeSessionID: next.RuntimeSessionID, LeaseFamilyID: next.LeaseFamilyID, LeaseID: testExecutionID(81), Sequence: 2, Fingerprint: strings.Repeat("e", 64), CreatedAt: time.Now().UTC()}
	change := execution.ProductRenewalChange{Expected: state.Provenance, Candidate: next, Receipt: receipt}
	if _, err := s.store.DB().Exec(`CREATE TRIGGER reject_receipt BEFORE INSERT ON product_authorization_mutations BEGIN SELECT RAISE(ABORT,'controlled'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CommitProductRenewal(t.Context(), change); err == nil {
		t.Fatal("failed receipt committed")
	}
	check, err := s.ProductAuthorizationState(t.Context(), a.RunGroupID)
	if err != nil || !check.Provenance.Equal(state.Provenance) {
		t.Fatal("partial provenance escaped", err)
	}
	if _, err := s.store.DB().Exec(`DROP TRIGGER reject_receipt`); err != nil {
		t.Fatal(err)
	}
	ack, err := s.CommitProductRenewal(t.Context(), change)
	if err != nil || ack.Replayed || !ack.Receipt.Matches(receipt) {
		t.Fatal(ack, err)
	}
	ack, err = s.CommitProductRenewal(t.Context(), change)
	if err != nil || !ack.Replayed {
		t.Fatal("retry not replayed", ack, err)
	}
	conflict := change
	conflict.Receipt.Fingerprint = strings.Repeat("f", 64)
	if _, err = s.CommitProductRenewal(t.Context(), conflict); !errors.Is(err, xerror.ErrProductRunConflict) {
		t.Fatal(err)
	}
	stale := change
	stale.Receipt.RequestID = testExecutionID(82)
	if _, err = s.CommitProductRenewal(t.Context(), stale); !errors.Is(err, xerror.ErrExecutionStaleState) {
		t.Fatal(err)
	}
	noop := change
	noop.Expected = next
	noop.Receipt.RequestID = testExecutionID(83)
	if _, err = s.CommitProductRenewal(t.Context(), noop); err != nil {
		t.Fatal(err)
	}
	final, err := s.SnapshotByID(t.Context(), a.RunGroupID)
	if err != nil || final.Cursor != "5" {
		t.Fatal("admission/advancing renewal event count changed", final.Cursor, err)
	}
	found, ok, err := s.ProductMutationByRequest(t.Context(), receipt.RequestID)
	if err != nil || !ok || !found.Matches(receipt) {
		t.Fatal(found, ok, err)
	}
	var count int
	if err := s.store.DB().QueryRow(`SELECT count(*) FROM product_authorization_mutations`).Scan(&count); err != nil || count != 2 {
		t.Fatal(count, err)
	}
}

func TestJ14ReauthorizationAtomicReceipts(t *testing.T) {
	s := executionStore(t)
	a := productAdmission()
	if _, err := s.Admit(t.Context(), a); err != nil {
		t.Fatal(err)
	}
	cp := services.NewCheckpointService(s, nil)
	defer cp.Shutdown(context.Background())
	members := make([]execution.Boundary, len(a.Devices))
	for i, d := range a.Devices {
		members[i] = execution.Boundary{DeviceExecutionID: d.DeviceExecutionID, Status: constants.ExecutionQueued, NextNodeID: d.EntryNodeID}
	}
	if _, err := cp.PauseGroup(t.Context(), execution.GroupControlRequest{RunGroupID: a.RunGroupID, Members: members, Now: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	state, err := s.ProductAuthorizationState(t.Context(), a.RunGroupID)
	if err != nil {
		t.Fatal(err)
	}
	next := state.Provenance
	next.RuntimeSessionID = testExecutionID(88)
	next.Sequence = 3
	next.RefreshAfter = next.RefreshAfter.Add(time.Minute)
	next.ExpiresAt = next.ExpiresAt.Add(time.Minute)
	next.AuthorizationState = "ACTIVE"
	next.RenewalReason = ""
	receipt := execution.ProductMutation{RequestID: testExecutionID(89), Operation: constants.ProductMutationReauthorize, RunGroupID: a.RunGroupID, RuntimeSessionID: next.RuntimeSessionID, LeaseFamilyID: next.LeaseFamilyID, LeaseID: testExecutionID(90), Sequence: next.Sequence, Fingerprint: strings.Repeat("f", 64), CreatedAt: time.Now().UTC()}
	change := execution.ProductRenewalChange{Expected: state.Provenance, Candidate: next, Receipt: receipt}
	if _, err = s.CommitProductReauthorization(t.Context(), change); !errors.Is(err, xerror.ErrExecutionControlState) {
		t.Fatal("unexpired authority replaced", err)
	}
	if _, err = cp.PublishProductAuthorization(t.Context(), execution.ProductPublication{RunGroupID: a.RunGroupID, Expected: state.Provenance, State: "EXPIRED", Now: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	state, err = s.ProductAuthorizationState(t.Context(), a.RunGroupID)
	if err != nil {
		t.Fatal(err)
	}
	change.Expected = state.Provenance
	before, err := s.EventWatermark(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.store.DB().Exec(`CREATE TRIGGER reject_reauthorization_event BEFORE INSERT ON execution_events WHEN NEW.event_type='AUTHORIZATION_STATE_CHANGED' AND json_extract(NEW.payload_json,'$.state')='ACTIVE' BEGIN SELECT RAISE(ABORT,'controlled'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err = s.CommitProductReauthorization(t.Context(), change); err == nil {
		t.Fatal("failed event committed")
	}
	current, err := s.ProductAuthorizationState(t.Context(), a.RunGroupID)
	if err != nil || !current.Provenance.Equal(state.Provenance) || current.Provenance.AuthorizationState != "EXPIRED" {
		t.Fatal("partial replacement", err)
	}
	if _, found, err := s.ProductMutationByRequest(t.Context(), receipt.RequestID); err != nil || found {
		t.Fatal("orphan receipt", err)
	}
	if _, err = s.store.DB().Exec(`DROP TRIGGER reject_reauthorization_event`); err != nil {
		t.Fatal(err)
	}
	ack, err := s.CommitProductReauthorization(t.Context(), change)
	if err != nil || ack.Replayed {
		t.Fatal(ack, err)
	}
	ack, err = s.CommitProductReauthorization(t.Context(), change)
	if err != nil || !ack.Replayed {
		t.Fatal(ack, err)
	}
	after, err := s.EventWatermark(t.Context())
	if err != nil || after.Watermark != before.Watermark+1 {
		t.Fatal("not exactly one ACTIVE event", before, after, err)
	}
	snapshot, err := s.SnapshotByID(t.Context(), a.RunGroupID)
	if err != nil || snapshot.RunGroup.Status != constants.ExecutionPaused || snapshot.Product.RuntimeSessionID != next.RuntimeSessionID {
		t.Fatal(snapshot, err)
	}
	for _, d := range snapshot.DeviceExecutions {
		if d.Status != constants.ExecutionPaused {
			t.Fatal("authorization mutated device progress")
		}
	}
}
