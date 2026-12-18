package execution

import (
	"encoding/json"

	"github.com/A2MaTex/a2matex-runtime/internal/execution/report"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
)

// ReportWrite is a private complete stage. The checkpoint owns its sequence and time.
type ReportWrite struct {
	Values json.RawMessage `json:"-"`
}

type DeviceReport struct {
	Values    json.RawMessage `json:"-"`
	Sequence  int64
	UpdatedAt int64
}

type ReportState struct {
	Schema json.RawMessage `json:"-"`
	Report *DeviceReport   `json:"-"`
}

// ReportQuery is internal: -1 starts before the first admission ordinal.
type ReportQuery struct {
	RunGroupID   string
	Kind         string
	AfterOrdinal int64
	Limit        int
}

func (q ReportQuery) Valid() bool {
	return ValidID(q.RunGroupID) && (q.Kind == constants.ExecutionKindDevelopment || q.Kind == constants.ExecutionKindProduct) &&
		q.AfterOrdinal >= -1 && q.Limit >= 1 && q.Limit <= constants.MaxAttemptPageSize
}

// StoredReportPage contains detached storage data, never a public response.
type StoredReportPage struct {
	Schema           json.RawMessage      `json:"-"`
	Status           string               `json:"-"`
	Devices          []StoredDeviceReport `json:"-"`
	NextAfterOrdinal *int64               `json:"-"`
}

type StoredDeviceReport struct {
	ID        string        `json:"-"`
	ADBSerial string        `json:"-"`
	Status    string        `json:"-"`
	Ordinal   int64         `json:"-"`
	CreatedAt int64         `json:"-"`
	Report    *DeviceReport `json:"-"`
}

// ReportPage is the explicit, locally authenticated report read projection.
type ReportPage struct {
	RunGroupID       string             `json:"runGroupId"`
	Status           string             `json:"status"`
	Columns          []report.Column    `json:"columns"`
	Devices          []DeviceReportView `json:"devices"`
	NextAfterOrdinal *int64             `json:"nextAfterOrdinal"`
}

type DeviceReportView struct {
	DeviceExecutionID string        `json:"deviceExecutionId"`
	ADBSerial         string        `json:"adbSerial"`
	Status            string        `json:"status"`
	Report            *ReportResult `json:"report"`
}

type ReportResult struct {
	Values    json.RawMessage `json:"values"`
	UpdatedAt string          `json:"updatedAt"`
}
