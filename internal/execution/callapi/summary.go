package callapi

import "github.com/A2MaTex/a2matex-runtime/pkg/constants"

// AttemptSummary contains only observations safe for attempt history and events.
// It is not the handler output: response text remains in execution RAM.
type AttemptSummary struct {
	RemoteOutcome     string `json:"remoteOutcome"`
	StatusCode        *int   `json:"statusCode,omitempty"`
	HTTPOk            *bool  `json:"httpOk,omitempty"`
	ResponseTruncated *bool  `json:"responseTruncated,omitempty"`
	UploadedBytes     *int64 `json:"uploadedBytes,omitempty"`
}

func (s AttemptSummary) Valid() bool {
	if s.UploadedBytes != nil && (*s.UploadedBytes < 0 || *s.UploadedBytes > constants.CallAPIMaxArtifactBytes) {
		return false
	}
	if (s.StatusCode == nil) != (s.HTTPOk == nil) {
		return false
	}
	if s.StatusCode != nil && (*s.StatusCode < 200 || *s.StatusCode > 599 || *s.HTTPOk != (*s.StatusCode < 300)) {
		return false
	}
	switch s.RemoteOutcome {
	case constants.CallAPIRemoteNotSent:
		return s.StatusCode == nil && s.ResponseTruncated == nil && s.UploadedBytes == nil
	case constants.CallAPIRemoteUnknown:
		return s.StatusCode == nil && s.ResponseTruncated == nil
	case constants.CallAPIRemoteResponseReceived:
		return s.ResponseTruncated == nil || s.StatusCode != nil
	default:
		return false
	}
}

func (s AttemptSummary) Successful() bool {
	return s.Valid() && s.RemoteOutcome == constants.CallAPIRemoteResponseReceived &&
		s.StatusCode != nil && s.ResponseTruncated != nil && s.UploadedBytes != nil
}

// Clone detaches every optional field from handler-owned storage.
func (s AttemptSummary) Clone() AttemptSummary {
	if s.StatusCode != nil {
		value := *s.StatusCode
		s.StatusCode = &value
	}
	if s.HTTPOk != nil {
		value := *s.HTTPOk
		s.HTTPOk = &value
	}
	if s.ResponseTruncated != nil {
		value := *s.ResponseTruncated
		s.ResponseTruncated = &value
	}
	if s.UploadedBytes != nil {
		value := *s.UploadedBytes
		s.UploadedBytes = &value
	}
	return s
}

func (s AttemptSummary) Equal(other AttemptSummary) bool {
	return s.RemoteOutcome == other.RemoteOutcome && sameOptional(s.StatusCode, other.StatusCode) &&
		sameOptional(s.HTTPOk, other.HTTPOk) && sameOptional(s.ResponseTruncated, other.ResponseTruncated) &&
		sameOptional(s.UploadedBytes, other.UploadedBytes)
}

func sameOptional[T comparable](a, b *T) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}
