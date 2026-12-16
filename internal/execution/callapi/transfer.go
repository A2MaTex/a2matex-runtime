package callapi

import "io"

// UploadPart is an attempt-scoped managed artifact reader, never a host path.
type UploadPart struct {
	ID, Filename, MediaType string
	ByteLength              int64
	Reader                  io.ReadCloser
}

// Result contains sensitive attempt-local data, never a persistence or SSE DTO.
type Result struct {
	StatusCode        int
	ResponseText      string
	ResponseTruncated bool
	RemoteOutcome     string
	RequestComplete   bool
	ResponseJSON      []byte
}

// Summary includes only observations established by the actual joined transfer.
func (r Result) Summary(payload int64, responseComplete bool) AttemptSummary {
	s := AttemptSummary{RemoteOutcome: r.RemoteOutcome}
	if r.StatusCode >= 200 && r.StatusCode <= 599 {
		status, ok := r.StatusCode, r.StatusCode < 300
		s.StatusCode, s.HTTPOk = &status, &ok
		if responseComplete {
			truncated := r.ResponseTruncated
			s.ResponseTruncated = &truncated
		}
	}
	if r.RequestComplete {
		s.UploadedBytes = &payload
	}
	return s
}
