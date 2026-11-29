package repositories

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/A2MaTex/a2matex-runtime/internal/execution"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
	xerror "github.com/A2MaTex/a2matex-runtime/pkg/x-error"
)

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
	if err != nil || final.Cursor != "3" {
		t.Fatal("renewal emitted an event before J13", final.Cursor, err)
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
