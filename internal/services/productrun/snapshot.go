package productrun

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/A2MaTex/a2matex-runtime/internal/execution"
	packagevalidation "github.com/A2MaTex/a2matex-runtime/internal/validation/productpackage"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
	xerror "github.com/A2MaTex/a2matex-runtime/pkg/x-error"
)

type AuthorizationView = execution.AuthorizationView

type Device struct {
	ID            string               `json:"id"`
	ADBSerial     string               `json:"adbSerial"`
	Status        string               `json:"status"`
	CreatedAt     string               `json:"createdAt"`
	StartedAt     *string              `json:"startedAt"`
	FinishedAt    *string              `json:"finishedAt"`
	TerminalError *xerror.CommandError `json:"terminalError"`
}
type Snapshot struct {
	Cursor        string                          `json:"cursor"`
	RunGroup      execution.RunGroup              `json:"runGroup"`
	Devices       []Device                        `json:"deviceExecutions"`
	Product       packagevalidation.PublicPackage `json:"product"`
	Authorization AuthorizationView               `json:"authorization"`
}

func SafeError(code string) *xerror.CommandError { return execution.ProductSafeError(code) }

func savedView(raw execution.Snapshot) (Snapshot, error) {
	if raw.Product == nil {
		return Snapshot{}, xerror.ErrExecutionNotFound
	}
	p := *raw.Product
	if !execution.ValidAuthorizationProjection(p) || ((raw.RunGroup.Status != constants.ExecutionRunning && raw.RunGroup.Status != constants.ExecutionPaused) != (p.AuthorizationState == string(constants.ProductAuthorizationEnded))) {
		return Snapshot{}, xerror.ErrRecoveryIntegrity
	}
	result := Snapshot{Cursor: raw.Cursor, RunGroup: raw.RunGroup, Product: p.Package, Authorization: p.Authorization(raw.RunGroup.ID), Devices: make([]Device, len(raw.DeviceExecutions))}
	for i, d := range raw.DeviceExecutions {
		result.Devices[i] = Device{ID: d.ID, ADBSerial: d.ADBSerial, Status: d.Status, CreatedAt: d.CreatedAt, StartedAt: d.StartedAt, FinishedAt: d.FinishedAt}
		if len(d.TerminalError) > 0 {
			var command *xerror.CommandError
			if json.Unmarshal(d.TerminalError, &command) != nil {
				return Snapshot{}, xerror.ErrRecoveryIntegrity
			}
			if command != nil {
				result.Devices[i].TerminalError = SafeError(command.Code)
			}
		}
	}
	return result, nil
}

func (s *Service) project(ctx context.Context, raw execution.Snapshot) (Snapshot, error) {
	result, err := savedView(raw)
	if err != nil {
		return Snapshot{}, err
	}
	if raw.RunGroup.Status != constants.ExecutionRunning && raw.RunGroup.Status != constants.ExecutionPaused {
		return result, nil
	}
	err = s.checkLiveAuthorization(ctx, raw.RunGroup.ID, *raw.Product)
	if errors.Is(err, xerror.ErrExecutionNotFound) {
		again, readErr := s.repository.SnapshotByID(ctx, raw.RunGroup.ID)
		if readErr != nil {
			return Snapshot{}, readErr
		}
		if again.RunGroup.Status != constants.ExecutionRunning && again.RunGroup.Status != constants.ExecutionPaused {
			return savedView(again)
		}
		return Snapshot{}, xerror.ErrRecoveryIntegrity
	}
	return result, err
}

// Action classifies before control submission; only safe snapshots leave this facade.
func (s *Service) Action(ctx context.Context, id, action string) (Snapshot, constants.GroupControlDisposition, error) {
	raw, err := s.repository.SnapshotByID(ctx, id)
	if err != nil {
		return Snapshot{}, "", err
	}
	if raw.Product == nil {
		return Snapshot{}, "", xerror.ErrExecutionNotFound
	}
	var disposition constants.GroupControlDisposition
	switch action {
	case constants.RunActionPause:
		disposition, err = s.owner.Pause(ctx, id)
	case constants.RunActionResume:
		disposition, err = s.owner.Resume(ctx, id)
	case constants.RunActionCancel:
		if raw.RunGroup.Status == constants.ExecutionCancelled {
			snap, err := s.project(ctx, raw)
			return snap, constants.GroupControlAlreadyTarget, err
		}
		disposition, err = s.owner.Cancel(ctx, id)
	default:
		return Snapshot{}, "", xerror.ErrProductSessionInvalid
	}
	if err != nil && !errors.Is(err, xerror.ErrExecutionControlState) && !errors.Is(err, xerror.ErrProductAuthorizationExpired) {
		return Snapshot{}, "", err
	}
	snapshot, readErr := s.ByID(ctx, id)
	if readErr != nil {
		return Snapshot{}, disposition, readErr
	}
	return snapshot, disposition, err
}
