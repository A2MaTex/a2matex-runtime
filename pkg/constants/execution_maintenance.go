package constants

import "time"

const (
	AttemptPruneBatchSize       = 128
	MaintenanceInterval         = time.Second
	MaintenanceCatchUpInterval  = 100 * time.Millisecond
	MaintenanceRetryInterval    = time.Second
	MaintenanceFailureLimit     = 3
	AttemptRetentionBacklogGoal = 1024
)
