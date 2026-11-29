package execution

import "context"

// AttemptSweepPosition is the exclusive key of the last examined attempt.
// Zero starts a sweep. The key remains valid after the corresponding row expires.
type AttemptSweepPosition struct {
	DeviceExecutionID string
	Sequence          int64
}

type AttemptPruneResult struct {
	Examined int
	Removed  int
	Next     AttemptSweepPosition
	End      bool
}

type AttemptMaintenanceRepository interface {
	PruneAttempts(context.Context, AttemptSweepPosition) (AttemptPruneResult, error)
}
