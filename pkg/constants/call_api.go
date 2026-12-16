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
	CallAPINetworkSchemaVersion = 1
	CallAPIResponseBufferBytes  = 4 * 1024
	CallAPIMaxWireBodyBytes     = CallAPIMaxArtifactBytes + CallAPIMaxTextBodyBytes

	HTTPDestinationBlocked  = "HTTP_DESTINATION_BLOCKED"
	HTTPTransportFailed     = "HTTP_TRANSPORT_FAILED"
	HTTPOutcomeUnknown      = "HTTP_OUTCOME_UNKNOWN"
	HTTPResponseUnsupported = "HTTP_RESPONSE_UNSUPPORTED"

	CallAPIRemoteNotSent          = "NOT_SENT"
	CallAPIRemoteUnknown          = "UNKNOWN"
	CallAPIRemoteResponseReceived = "RESPONSE_RECEIVED"
)
