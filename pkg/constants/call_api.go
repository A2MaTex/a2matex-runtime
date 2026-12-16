package constants

const (
	CallAPINodeType             = "network.http.request"
	CallAPIMinimumVersion       = "0.4.0"
	CallAPIDefaultTimeoutMS     = 30_000
	CallAPIMaxConfigBytes       = 64 * 1024
	CallAPIMaxJSONDepth         = 16
	CallAPIConfigDepthAllowance = 2
	CallAPIMaxURLBytes          = 8 * 1024
	CallAPIMaxHeaderBytes       = 16 * 1024
	CallAPIMaxTextBodyBytes     = 64 * 1024
	CallAPIMaxArtifactBytes     = 64 * 1024 * 1024
	CallAPIMaxResponseTextBytes = 2048
	CallAPIMaxResponseJSONBytes = CallAPIMaxTextBodyBytes
	CallAPIBaseOutputCount      = 5
	CallAPINetworkSchemaVersion = 1
	CallAPIResponseBufferBytes  = 4 * 1024
	CallAPIMaxWireBodyBytes     = CallAPIMaxArtifactBytes + CallAPIMaxTextBodyBytes

	HTTPDestinationBlocked       = "HTTP_DESTINATION_BLOCKED"
	HTTPTransportFailed          = "HTTP_TRANSPORT_FAILED"
	HTTPOutcomeUnknown           = "HTTP_OUTCOME_UNKNOWN"
	HTTPResponseUnsupported      = "HTTP_RESPONSE_UNSUPPORTED"
	HTTPStatusRejected           = "HTTP_STATUS_REJECTED"
	HTTPResponseExtractionFailed = "HTTP_RESPONSE_EXTRACTION_FAILED"

	HTTPDestinationBlockedMessage       = "HTTP destination is blocked or its TLS identity could not be verified"
	HTTPTransportFailedMessage          = "HTTP connection or transfer failed"
	HTTPOutcomeUnknownMessage           = "HTTP request outcome is unknown; the request was not retried"
	HTTPResponseUnsupportedMessage      = "HTTP response protocol or encoding is unsupported"
	HTTPStatusRejectedMessage           = "HTTP response status was rejected by the node configuration"
	HTTPArtifactUnavailableMessage      = "Artifact is unavailable for this execution"
	HTTPInputUnsupportedMessage         = "HTTP request configuration is unsupported"
	HTTPOutputInvalidMessage            = "HTTP node output is invalid"
	HTTPResponseExtractionFailedMessage = "Could not extract configured values from the HTTP JSON response"

	CallAPIRemoteNotSent          = "NOT_SENT"
	CallAPIRemoteUnknown          = "UNKNOWN"
	CallAPIRemoteResponseReceived = "RESPONSE_RECEIVED"
)
