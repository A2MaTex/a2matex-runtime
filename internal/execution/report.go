package execution

import "encoding/json"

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
