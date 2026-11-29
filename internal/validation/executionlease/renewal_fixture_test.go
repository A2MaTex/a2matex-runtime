package executionlease

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
)

func TestBackendRenewalHandoff(t *testing.T) {
	raw, err := os.ReadFile("testdata/renewal/protocol-vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	manifestRaw, err := os.ReadFile("testdata/renewal/manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	var manifest struct {
		CaseCount int
		Files     []struct{ Path, SHA256 string }
	}
	if err = json.Unmarshal(manifestRaw, &manifest); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	if len(manifest.Files) != 1 || manifest.Files[0].SHA256 != "83b5ea096e243f4eb1f63fd86ba0805977503762747bbc6b144967e434b65997" || manifest.Files[0].SHA256 != hex.EncodeToString(sum[:]) {
		t.Fatal("Backend fixture digest/count changed")
	}
	var data struct {
		VerificationKeys map[string]string
		Initial          struct{ Lease, ServerTime string }
		Cases            []struct {
			Name, Clock, CurrentLease string
			ExpectedStatus            int
			Authorization             *struct{ Lease, ServerTime string }
		}
	}
	if err = json.Unmarshal(raw, &data); err != nil {
		t.Fatal(err)
	}
	if len(data.Cases) != 6 {
		t.Fatal("missing cases")
	}
	v, err := New(Options{VerificationKeys: data.VerificationKeys})
	if err != nil {
		t.Fatal(err)
	}
	now, err := time.Parse(constants.ExecutionTimestampLayout, data.Initial.ServerTime)
	if err != nil {
		t.Fatal(err)
	}
	v.anchor = now
	v.since = func(time.Time) time.Duration { return 0 }
	payload, err := base64.RawURLEncoding.DecodeString(strings.Split(data.Initial.Lease, ".")[1])
	if err != nil {
		t.Fatal(err)
	}
	var claims map[string]any
	if err = json.Unmarshal(payload, &claims); err != nil {
		t.Fatal(err)
	}
	binding := expected(claims)
	initial, err := v.Verify(t.Context(), Request{Compact: data.Initial.Lease, Mode: constants.LeaseVerificationInitial, Expected: binding})
	if err != nil {
		t.Fatal(err)
	}
	grants := map[string]*Verified{data.Initial.Lease: initial.Grant}
	for _, tc := range data.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			if tc.Authorization == nil {
				if tc.ExpectedStatus != 409 {
					t.Fatal("unexpected Backend-only denial")
				}
				return
			}
			clock, err := time.Parse(constants.ExecutionTimestampLayout, tc.Clock)
			if err != nil {
				t.Fatal(err)
			}
			v.since = func(time.Time) time.Duration { return clock.Sub(now) }
			current := grants[tc.CurrentLease]
			if current == nil {
				t.Fatal("missing accepted predecessor")
			}
			result, err := v.Verify(t.Context(), Request{Compact: tc.Authorization.Lease, Mode: constants.LeaseVerificationRenew, Current: current, Expected: binding})
			if err != nil {
				t.Fatal(err)
			}
			replay := tc.Name == "identical-current-replay"
			if result.Replayed != replay {
				t.Fatal("incorrect replay classification")
			}
			if replay && result.Grant != current {
				t.Fatal("Backend replay reset anchor")
			}
			grants[tc.Authorization.Lease] = result.Grant
		})
	}
}
