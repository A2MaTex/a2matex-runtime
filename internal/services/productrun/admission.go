package productrun

import (
	"github.com/A2MaTex/a2matex-runtime/internal/execution"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
	xerror "github.com/A2MaTex/a2matex-runtime/pkg/x-error"
)

// admissionView is historical: consulting a live owner here would skip startup events.
func admissionView(raw *execution.Snapshot, admission execution.Admission) (Snapshot, error) {
	if raw == nil || raw.Product == nil || admission.Product == nil || raw.RunGroup.ID != admission.RunGroupID || raw.RunGroup.RequestID != admission.RequestID ||
		raw.RunGroup.Status != constants.ExecutionRunning || raw.Product.AuthorizationState != string(constants.ProductAuthorizationActive) || !raw.Product.Equal(*admission.Product) || len(raw.DeviceExecutions) != len(admission.Devices) {
		return Snapshot{}, xerror.ErrRunAdmissionContract
	}
	if _, err := execution.ParseEventCursor(raw.Cursor); err != nil {
		return Snapshot{}, xerror.ErrRunAdmissionContract
	}
	selected := make(map[string]execution.AdmissionDevice, len(admission.Devices))
	for _, device := range admission.Devices {
		selected[device.DeviceExecutionID] = device
	}
	for _, d := range raw.DeviceExecutions {
		expected, found := selected[d.ID]
		delete(selected, d.ID)
		if !found || d.ID != expected.DeviceExecutionID || d.ADBSerial != expected.ADBSerial || d.Status != constants.ExecutionQueued || d.NextNodeID == nil || *d.NextNodeID != expected.EntryNodeID || d.StartedAt != nil || d.FinishedAt != nil || len(d.TerminalError) != 0 && string(d.TerminalError) != "null" {
			return Snapshot{}, xerror.ErrRunAdmissionContract
		}
	}
	return savedView(*raw)
}
