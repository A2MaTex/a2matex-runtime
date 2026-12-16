package constants

const (
	ScreenshotNodeType     = "android.screenshot"
	ScreenshotMediaType    = "image/png"
	ScreenshotFullScreen   = "FULL_SCREEN"
	PersistenceFailed      = "PERSISTENCE_FAILED"
	MaxScreenshotBytes     = 16 * 1024 * 1024
	MaxScreenshotDimension = 4096
	MaxScreenshotPixels    = 12_000_000
	ArtifactCapacityBytes  = 256 * 1024 * 1024
	ArtifactCapacityFiles  = 1024
	ArtifactEvictionBatch  = 16
	ArtifactUnavailable    = "ARTIFACT_UNAVAILABLE"
)
