package productauthorization

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/A2MaTex/a2matex-runtime/internal/execution"
	packagevalidation "github.com/A2MaTex/a2matex-runtime/internal/validation/productpackage"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
)

type publicationWriter struct {
	PauseWriter
	publish func(context.Context, Publication) (execution.ProductPublicationAck, error)
}

func (w publicationWriter) PublishAuthorization(ctx context.Context, p Publication) (execution.ProductPublicationAck, error) {
	return w.publish(ctx, p)
}

func publicationProvenance(s Snapshot) execution.ProductProvenance {
	return execution.ProductProvenance{Package: packagevalidation.PublicPackage{ProductID: s.ExecutionID, ReleaseID: s.RuntimeSessionID, Version: "1.0.0", PackageHash: strings.Repeat("a", 64)},
		RuntimeIRHash: strings.Repeat("b", 64), RootHash: strings.Repeat("c", 64), RuntimeSessionID: s.RuntimeSessionID, LeaseFamilyID: s.LeaseFamilyID, Sequence: s.Sequence, RefreshAfter: s.RefreshAt, ExpiresAt: s.ExpiresAt, AuthorizationState: string(s.Phase), RenewalReason: func() string {
			if s.Phase == constants.ProductAuthorizationRenewalRequired {
				return string(s.RenewalReason)
			}
			return ""
		}()}
}

func TestJ13MonitorPublicationIsBoundedAndJoined(t *testing.T) {
	t.Run("one required then settled expiry", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			c, clock, _ := setup(t)
			var calls atomic.Int32
			c.writer = publicationWriter{PauseWriter: c.writer, publish: func(ctx context.Context, p Publication) (execution.ProductPublicationAck, error) {
				calls.Add(1)
				return execution.ProductPublicationAck{Disposition: constants.ProductPublicationCommitted, Provenance: publicationProvenance(p.Snapshot)}, nil
			}}
			done := start(c, t.Context())
			defer end(t, c, done)
			synctest.Wait()
			clock.set(c.Snapshot().RefreshAt)
			synctest.Wait()
			for i := 0; i < 1000; i++ {
				if _, err := c.Observe(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			synctest.Wait()
			if calls.Load() != 1 {
				t.Fatal("per-observation publication", calls.Load())
			}
			clock.set(c.Snapshot().ExpiresAt)
			synctest.Wait()
			if calls.Load() != 2 || c.Snapshot().Phase != constants.ProductAuthorizationExpired {
				t.Fatal("settled expiry not published", calls.Load(), c.Snapshot())
			}
		})
	})
	t.Run("stop joins blocked callback", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			c, clock, _ := setup(t)
			entered := make(chan struct{})
			released := make(chan struct{})
			c.writer = publicationWriter{PauseWriter: c.writer, publish: func(ctx context.Context, _ Publication) (execution.ProductPublicationAck, error) {
				close(entered)
				<-ctx.Done()
				close(released)
				return execution.ProductPublicationAck{}, ctx.Err()
			}}
			done := start(c, t.Context())
			synctest.Wait()
			clock.set(c.Snapshot().RefreshAt)
			synctest.Wait()
			<-entered
			c.End()
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			select {
			case <-released:
			default:
				t.Fatal("callback survived monitor")
			}
		})
	})
}
