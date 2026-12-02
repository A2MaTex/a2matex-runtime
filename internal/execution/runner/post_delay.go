package runner

import (
	"context"
	"time"

	xerror "github.com/A2MaTex/a2matex-runtime/pkg/x-error"
)

// postDelayParked distinguishes an authorization epoch fence from actual stop.
func postDelayParked(request Request) bool {
	if request.Control != nil && request.Control().GroupCancellation {
		return false
	}
	select {
	case <-request.Park:
		return true
	default:
		return false
	}
}

// waitPostDelay returns false on Pause so the caller re-enters its boundary gate.
// It owns only its timer; the lifecycle owner owns all notification channels.
func waitPostDelay(ctx context.Context, request Request, pause <-chan struct{}, due time.Time) (bool, error) {
	check := func() error {
		if postDelayParked(request) {
			return xerror.ErrProductRunParked
		}
		return lifecycleError(ctx, request)
	}
	if err := check(); err != nil {
		return false, err
	}
	remaining := time.Until(due)
	if remaining <= 0 {
		return true, nil
	}
	timer := time.NewTimer(remaining)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false, check()
	case <-request.Park:
		return false, check()
	case <-pause:
		return false, nil
	case <-timer.C:
		return true, nil
	}
}
