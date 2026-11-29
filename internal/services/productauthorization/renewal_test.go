package productauthorization

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
	xerror "github.com/A2MaTex/a2matex-runtime/pkg/x-error"
	"github.com/google/uuid"
)

func renewedToken(t *testing.T, key ed25519.PrivateKey, compact string) string {
	t.Helper()
	parts := strings.Split(compact, ".")
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatal(err)
	}
	var claims map[string]any
	if err := json.Unmarshal(raw, &claims); err != nil {
		t.Fatal(err)
	}
	claims["leaseId"] = uuid.NewString()
	claims["sequence"] = 3
	claims["refreshAfter"] = claims["refreshAfter"].(float64) + 120
	claims["expiresAt"] = claims["expiresAt"].(float64) + 120
	raw, err = json.Marshal(claims)
	if err != nil {
		t.Fatal(err)
	}
	unsigned := parts[0] + "." + base64.RawURLEncoding.EncodeToString(raw)
	return unsigned + "." + base64.RawURLEncoding.EncodeToString(ed25519.Sign(key, []byte(unsigned)))
}
func TestRenewalFencesAndAnchoredExpiry(t *testing.T) {
	g, v, key, token := grantMaterial(t)
	clock := &manualClock{now: time.Now(), timers: map[*manualTimer]time.Time{}}
	owner := &controlledOwner{}
	c, err := New(g, owner, pauseFunc(confirmed), Options{Clock: clock})
	if err != nil {
		t.Fatal(err)
	}
	before := c.Snapshot()
	decision, err := c.BeforeAttempt(t.Context(), 1000)
	if err != nil {
		t.Fatal(err)
	}
	candidate := renewedToken(t, key, token)
	plan, err := c.PrepareRenewal(t.Context(), v, candidate, g.Claims().RuntimeSessionID)
	if err != nil {
		t.Fatal(err)
	}
	after, err := c.InstallRenewal(t.Context(), plan)
	if err != nil {
		t.Fatal(err)
	}
	if after.Generation != before.Generation || after.Sequence != 3 || !after.ExpiresAt.After(before.ExpiresAt) {
		t.Fatal("bad renewal", after)
	}
	if err := c.MatchFence(t.Context(), before.Fence(), constants.ProductQuiesceBudget); !errors.Is(err, xerror.ErrProductAuthorizationSuperseded) {
		t.Fatal("stale callback allowed", err)
	}
	if _, err := c.BeforeDispatch(t.Context(), 1000, decision); err != nil {
		t.Fatal("valid in-flight decision rejected", err)
	}
	noop, err := c.PrepareRenewal(t.Context(), v, candidate, g.Claims().RuntimeSessionID)
	if err != nil {
		t.Fatal(err)
	}
	if !noop.Replayed() {
		t.Fatal("same grant not replay")
	}
	same, err := c.InstallRenewal(t.Context(), noop)
	if err != nil || same != after {
		t.Fatal("no-op changed deadlines/revision", same, err)
	}
	clock.set(before.ExpiresAt.Add(time.Millisecond))
	if err := c.MatchFence(t.Context(), before.Fence(), constants.ProductQuiesceExpiry); !errors.Is(err, xerror.ErrProductAuthorizationSuperseded) {
		t.Fatal(err)
	}
	live, err := c.Observe(t.Context())
	if err != nil || live.Phase == constants.ProductAuthorizationExpiring {
		t.Fatal("old timer expired new grant", live, err)
	}
	clock.set(after.ExpiresAt)
	if _, err := c.PrepareRenewal(t.Context(), v, renewedToken(t, key, candidate), g.Claims().RuntimeSessionID); !errors.Is(err, xerror.ErrProductAuthorizationExpired) {
		t.Fatal("expired revived", err)
	}
	c.End()
	if _, err := c.PrepareRenewal(t.Context(), v, candidate, g.Claims().RuntimeSessionID); !errors.Is(err, xerror.ErrExecutionControlState) {
		t.Fatal(err)
	}
}
func TestRenewalSupersedesDrainingWaiter(t *testing.T) {
	g, v, key, token := grantMaterial(t)
	clock := &manualClock{now: time.Now(), timers: map[*manualTimer]time.Time{}}
	entered := make(chan struct{})
	joined := make(chan struct{})
	owner := &controlledOwner{quiesce: func(ctx context.Context, _ string, _ uint64, _ constants.ProductQuiesceMode) (Quiescence, error) {
		close(entered)
		<-ctx.Done()
		close(joined)
		return Quiescence{}, ctx.Err()
	}, fail: func(err error) { t.Errorf("stale drain fatal: %v", err) }}
	c, err := New(g, owner, pauseFunc(confirmed), Options{Clock: clock})
	if err != nil {
		t.Fatal(err)
	}
	decision, err := c.BeforeAttempt(t.Context(), 60000)
	if err != nil || decision.Kind != constants.ProductAttemptHold {
		t.Fatal(decision, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- c.Run(ctx) }()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("no drain")
	}
	plan, err := c.PrepareRenewal(t.Context(), v, renewedToken(t, key, token), g.Claims().RuntimeSessionID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = c.InstallRenewal(t.Context(), plan); err != nil {
		t.Fatal(err)
	}
	select {
	case <-joined:
	case <-time.After(time.Second):
		t.Fatal("old drain not cancelled/joined")
	}
	clock.set(g.ExpiresAt().Add(time.Millisecond))
	live, err := c.Observe(t.Context())
	if err != nil || live.Phase != constants.ProductAuthorizationActive {
		t.Fatal(live, err)
	}
	cancel()
	select {
	case err = <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("monitor not joined")
	}
}

func TestRenewalExpiryWinsBeforeInstall(t *testing.T) {
	for _, offset := range []time.Duration{-time.Nanosecond, 0} {
		t.Run(offset.String(), func(t *testing.T) {
			g, v, key, token := grantMaterial(t)
			clock := &manualClock{now: time.Now(), timers: map[*manualTimer]time.Time{}}
			c, err := New(g, &controlledOwner{}, pauseFunc(confirmed), Options{Clock: clock})
			if err != nil {
				t.Fatal(err)
			}
			plan, err := c.PrepareRenewal(t.Context(), v, renewedToken(t, key, token), g.Claims().RuntimeSessionID)
			if err != nil {
				t.Fatal(err)
			}
			clock.set(g.ExpiresAt().Add(offset))
			_, err = c.InstallRenewal(t.Context(), plan)
			if offset == 0 {
				if !errors.Is(err, xerror.ErrProductAuthorizationExpired) {
					t.Fatal("old hard expiry did not win", err)
				}
			} else if err != nil {
				t.Fatal("before-boundary install rejected", err)
			}
		})
	}
}
