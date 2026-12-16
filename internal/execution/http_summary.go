package execution

import (
	"bytes"
	"context"
	"encoding/json"
	"unicode/utf8"

	"github.com/A2MaTex/a2matex-runtime/internal/execution/callapi"
	"github.com/A2MaTex/a2matex-runtime/internal/execution/ir"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
)

// HTTPAttemptSummary is shared with handlers without importing execution services.
type HTTPAttemptSummary = callapi.AttemptSummary

// DecodeHTTPSummary rejects unknown, duplicate and null fields before decoding.
func DecodeHTTPSummary(raw json.RawMessage) (HTTPAttemptSummary, bool) {
	var summary HTTPAttemptSummary
	if len(raw) > constants.MaxEventBytes || !utf8.Valid(raw) {
		return summary, false
	}
	fields, ok := eventFields(raw)
	if !ok {
		return summary, false
	}
	for key, value := range fields {
		if !oneOf(key, "remoteOutcome", "statusCode", "httpOk", "responseTruncated", "uploadedBytes") || bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			return summary, false
		}
	}
	if json.Unmarshal(raw, &summary) != nil {
		return summary, false
	}
	return summary, summary.Valid()
}

// HTTPOutputSummary validates the full execution output and projects its safe fields.
func HTTPOutputSummary(raw json.RawMessage) (HTTPAttemptSummary, bool) {
	return httpOutputSummary(raw, nil)
}

func HTTPNodeOutputSummary(ctx context.Context, raw json.RawMessage, config ir.Object) (HTTPAttemptSummary, bool) {
	encoded, err := json.Marshal(config)
	if err != nil {
		return HTTPAttemptSummary{}, false
	}
	c, issues := callapi.Decode(ctx, encoded)
	if len(issues) != 0 {
		return HTTPAttemptSummary{}, false
	}
	return httpOutputSummary(raw, c)
}

func httpOutputSummary(raw json.RawMessage, config *callapi.Config) (HTTPAttemptSummary, bool) {
	var summary HTTPAttemptSummary
	if len(raw) > constants.MaxEventBytes || !utf8.Valid(raw) {
		return summary, false
	}
	fields, ok := eventFields(raw)
	if !ok || fields["responseText"] == nil || (config == nil && len(fields) != constants.CallAPIBaseOutputCount) || (config != nil && !config.ValidResponseOutputs(ir.Object(fields))) {
		return summary, false
	}
	text, valid := ir.DecodeScalarString(fields["responseText"])
	if !valid || len(text) > constants.CallAPIMaxResponseTextBytes {
		return summary, false
	}
	for key := range fields {
		if key == "responseText" || !callapi.BaseOutput(key) {
			delete(fields, key)
		}
	}
	fields["remoteOutcome"] = json.RawMessage(`"RESPONSE_RECEIVED"`)
	encoded, err := json.Marshal(fields)
	if err != nil {
		return summary, false
	}
	summary, ok = DecodeHTTPSummary(encoded)
	return summary, ok && summary.Successful()
}

// HTTPErrorMessage returns the closed, non-sensitive HTTP/artifact failure vocabulary.
func HTTPErrorMessage(code string) string {
	switch code {
	case constants.HTTPDestinationBlocked:
		return constants.HTTPDestinationBlockedMessage
	case constants.HTTPTransportFailed:
		return constants.HTTPTransportFailedMessage
	case constants.HTTPOutcomeUnknown:
		return constants.HTTPOutcomeUnknownMessage
	case constants.HTTPResponseUnsupported:
		return constants.HTTPResponseUnsupportedMessage
	case constants.HTTPStatusRejected:
		return constants.HTTPStatusRejectedMessage
	case constants.HTTPResponseExtractionFailed:
		return constants.HTTPResponseExtractionFailedMessage
	case constants.ArtifactUnavailable:
		return constants.HTTPArtifactUnavailableMessage
	default:
		return ""
	}
}

// CallAPIErrorMessage also covers engine guards without exposing dynamic field names.
func CallAPIErrorMessage(code string) string {
	if message := HTTPErrorMessage(code); message != "" {
		return message
	}
	switch code {
	case constants.CommandInputUnsupported:
		return constants.HTTPInputUnsupportedMessage
	case constants.NodeOutputInvalid:
		return constants.HTTPOutputInvalidMessage
	case constants.NodeTimedOut:
		return constants.NodeTimedOutMessage
	case constants.InternalError:
		return constants.OutcomeInternalErrorMessage
	case constants.PersistenceFailed:
		return constants.PersistenceFailedMessage
	default:
		return ""
	}
}

func ValidCallAPIError(raw json.RawMessage) bool {
	fields, ok := eventFields(raw)
	return ok && validEventError(raw) &&
		CallAPIErrorMessage(stringField(fields["code"])) == stringField(fields["message"]) &&
		bytes.Equal(bytes.TrimSpace(fields["retryable"]), []byte("false"))
}
