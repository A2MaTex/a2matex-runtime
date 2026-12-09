package productauthorization

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/A2MaTex/a2matex-runtime/internal/validation/executionlease"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
	"github.com/google/uuid"
)

func TestJ14OpaqueReplacementFences(t *testing.T) {
	for _, mode := range []string{"install", "stop", "deadline"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				grant, v, key, token := grantMaterial(t)
				c, err := New(grant, &controlledOwner{}, pauseFunc(confirmed), Options{})
				if err != nil {
					t.Fatal(err)
				}
				decision, err := c.BeforeAttempt(t.Context(), 100)
				if err != nil {
					t.Fatal(err)
				}
				parts := strings.Split(renewedToken(t, key, token), ".")
				raw, _ := base64.RawURLEncoding.DecodeString(parts[1])
				var values map[string]any
				if err = json.Unmarshal(raw, &values); err != nil {
					t.Fatal(err)
				}
				values["runtimeSessionId"] = uuid.NewString()
				values["runtimeKeyThumbprint"] = strings.Repeat("d", 64)
				raw, _ = json.Marshal(values)
				unsigned := parts[0] + "." + base64.RawURLEncoding.EncodeToString(raw)
				compact := unsigned + "." + base64.RawURLEncoding.EncodeToString(ed25519.Sign(key, []byte(unsigned)))
				expected := grant.Claims()
				binding := executionlease.Expected{ExecutionID: expected.ExecutionID, ProductID: expected.ProductID, ReleaseID: expected.ReleaseID, PackageHash: expected.PackageHash}
				binding.RuntimeSessionID = values["runtimeSessionId"].(string)
				binding.RuntimeKeyThumbprint = values["runtimeKeyThumbprint"].(string)
				if _, err = c.PrepareReauthorization(t.Context(), v, compact, binding, c.Snapshot().Revision); err == nil {
					t.Fatal("live grant replaced")
				}
				time.Sleep(61 * time.Second)
				// Standalone controller fixture attests the owner's completed hard-expiry settlement.
				c.mu.Lock()
				c.state.Phase = constants.ProductAuthorizationExpired
				c.transitionLocked()
				c.mu.Unlock()
				old := c.Snapshot()
				plan, err := c.PrepareReauthorization(t.Context(), v, compact, binding, old.Revision)
				if err != nil {
					t.Fatal(err)
				}
				if mode == "stop" {
					c.End()
				}
				if mode == "deadline" {
					time.Sleep(120 * time.Second)
				}
				state, err := c.InstallReauthorization(t.Context(), plan)
				if mode != "install" {
					if err == nil {
						t.Fatal("stopped/expired replacement installed")
					}
					return
				}
				if err != nil || state.Generation != old.Generation || state.Revision <= old.Revision || state.RuntimeSessionID == old.RuntimeSessionID || state.Sequence != 3 || state.Phase != constants.ProductAuthorizationActive {
					t.Fatal(state, err)
				}
				if _, err = c.BeforeDispatch(t.Context(), 100, decision); err == nil {
					t.Fatal("old session dispatch decision survived replacement")
				}
				if err = c.MatchFence(t.Context(), old.Fence(), constants.ProductQuiesceExpiry); err == nil {
					t.Fatal("old callback still owns definition")
				}
				if _, err = c.InstallReauthorization(t.Context(), plan); err == nil {
					t.Fatal("candidate installed twice")
				}
			})
		})
	}
}
