package xerror

import "errors"

var ErrArtifactImageInvalid = errors.New("invalid screenshot PNG")

var (
	ErrArtifactCapacity = errors.New("screenshot storage capacity unavailable")
	ErrArtifactBusy     = errors.New("screenshot file is temporarily busy")
)
