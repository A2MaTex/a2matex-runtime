package execution

import (
	"bytes"
	"context"
	"encoding/json"
	"github.com/A2MaTex/a2matex-runtime/internal/execution/report"
	"strings"

	"github.com/A2MaTex/a2matex-runtime/internal/execution/ir"
	"github.com/google/uuid"
)

func ValidNodeID(id string) bool { return ir.ValidIdentifier(id) }

// ValidID reports whether id is a canonical Runtime UUID v4.
func ValidID(id string) bool {
	parsed, err := uuid.Parse(id)
	return err == nil &&
		parsed.Version() == 4 &&
		parsed.Variant() == uuid.RFC4122 &&
		parsed.String() == id
}

// ValidNewAdmission checks in-memory inputs for a new run without accessing SQLite.
func ValidNewAdmission(admission Admission) bool {
	if admission.ReportSchema != nil {
		columns, err := report.DecodeColumns(context.Background(), admission.ReportSchema)
		if err != nil {
			return false
		}
		canonical, err := json.Marshal(columns)
		if err != nil || !bytes.Equal(canonical, admission.ReportSchema) {
			return false
		}
	}
	if admission.Product != nil && !ValidProductProvenance(admission.Product) {
		return false
	}
	if !ValidID(admission.RunGroupID) || admission.Now.IsZero() ||
		len(admission.Devices) == 0 {
		return false
	}
	ids, serials := make(map[string]bool), make(map[string]bool)
	for _, device := range admission.Devices {
		if !ValidID(device.DeviceExecutionID) || !ValidNodeID(device.EntryNodeID) ||
			strings.TrimSpace(device.ADBSerial) == "" || ids[device.DeviceExecutionID] || serials[device.ADBSerial] {
			return false
		}
		ids[device.DeviceExecutionID], serials[device.ADBSerial] = true, true
	}
	return true
}
