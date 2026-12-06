package constants

import "time"

const (
	ADBVersionProbeTimeout = 3 * time.Second
	ADBDiscoveryTimeout    = 5 * time.Second
)

const (
	ADBReadinessTimeout           = 5 * time.Second
	DeviceInventoryRefreshTimeout = 20 * time.Second
	DeviceInventoryProbeLimit     = 4
	DevicePreflightTimeout        = 20 * time.Second
	DevicePreflightProbeLimit     = 4
)

const (
	MaxAndroidPixelCoordinate     = 100_000
	MaxAndroidScreenPercent       = 100
	MaxAndroidSwipeDurationMS     = 60_000
	MaxAndroidLongPressDurationMS = 60_000
	AndroidHierarchyMaxBytes      = 1 << 20
	AndroidHierarchyCleanup       = time.Second
	MaxAndroidInputTextLength     = 10_000
	MaxAndroidElementWaitMS       = 300_000
	AndroidElementProbeInterval   = 2 * time.Second
	AndroidElementCaptureTimeout  = 30 * time.Second

	AndroidTargetPixels   = "ABSOLUTE_PIXELS"
	AndroidTargetPercent  = "SCREEN_PERCENT"
	AndroidTargetSelector = "SELECTOR_ID"

	ADBUnavailable          = "ADB_UNAVAILABLE"
	CommandInputUnsupported = "COMMAND_INPUT_UNSUPPORTED"
	CommandStartFailed      = "COMMAND_START_FAILED"
	CommandFailed           = "COMMAND_FAILED"
	CommandTimedOut         = "COMMAND_TIMED_OUT"
)

// Android package-name bounds match the installed Launch App catalog definition.
const (
	MinAndroidPackageNameLength = 3
	MaxAndroidPackageNameLength = 255
	AndroidPackageNamePattern   = `^[A-Za-z][A-Za-z0-9_]*(?:\.[A-Za-z][A-Za-z0-9_]*)+$`
)

// AndroidSelectorIDCatalogPattern is the original Backend schema pattern.
const AndroidSelectorIDCatalogPattern = `^[^\s:]+:id/[^\s/]+$`

// AndroidSelectorIDPattern expands ECMAScript whitespace for Go regular expressions.
const AndroidSelectorIDPattern = `^[^` + androidSelectorSpace + `:]+:id/[^/` + androidSelectorSpace + `]+$`
const androidSelectorSpace = `\x09-\x0D\x20\x{00A0}\x{1680}\x{2000}-\x{200A}\x{2028}\x{2029}\x{202F}\x{205F}\x{3000}\x{FEFF}`

const (
	DeviceNotFound     = "DEVICE_NOT_FOUND"
	DeviceUnauthorized = "DEVICE_UNAUTHORIZED"
	DeviceOffline      = "DEVICE_OFFLINE"
	DeviceNotReady     = "DEVICE_NOT_READY"
	DeviceDisconnected = "DEVICE_DISCONNECTED"
)

const (
	AndroidKeyEnter  = "KEYCODE_ENTER"
	AndroidKeySearch = "KEYCODE_SEARCH"
	AndroidKeyTab    = "KEYCODE_TAB"
	AndroidKeyBack   = "KEYCODE_BACK"
	AndroidKeyHome   = "KEYCODE_HOME"
)

// Unicode text is delivered through the explicitly selected Android helper IME.
const (
	AndroidUnicodeIMEPackage = "com.android.adbkeyboard"
	AndroidUnicodeIME        = AndroidUnicodeIMEPackage + "/.AdbIME"
	AndroidUnicodeIMEFull    = AndroidUnicodeIMEPackage + "/" + AndroidUnicodeIMEPackage + ".AdbIME"
	AndroidUnicodeIMEAction  = "ADB_INPUT_B64"
	AndroidBroadcastSuccess  = "Broadcast completed: result=0"
)

// AndroidKeyCodes returns the supported catalog values without sharing mutable state.
func AndroidKeyCodes() []string {
	return []string{AndroidKeyEnter, AndroidKeySearch, AndroidKeyTab, AndroidKeyBack, AndroidKeyHome}
}
