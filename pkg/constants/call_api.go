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
)
