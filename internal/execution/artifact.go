package execution

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"

	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
)

type Artifact struct {
	ID, AttemptID, FileKey, MediaType string
	ByteLength                        int64
	Width, Height                     int
	Digest                            string
	CreatedAt                         int64
}

func ArtifactFileKey(id string) string { return id + ".png" }

func ValidScreenshotDimensions(width, height int) bool {
	return width > 0 && width <= constants.MaxScreenshotDimension &&
		height > 0 && height <= constants.MaxScreenshotDimension &&
		width*height <= constants.MaxScreenshotPixels
}

func (a Artifact) Valid() bool {
	if len(a.Digest) != sha256.Size*2 {
		return false
	}
	digest, err := hex.DecodeString(a.Digest)
	return ValidID(a.ID) && ValidID(a.AttemptID) && a.FileKey == ArtifactFileKey(a.ID) &&
		a.MediaType == constants.ScreenshotMediaType &&
		a.ByteLength > 0 && a.ByteLength <= constants.MaxScreenshotBytes && a.CreatedAt >= 0 &&
		ValidScreenshotDimensions(a.Width, a.Height) &&
		err == nil && hex.EncodeToString(digest) == a.Digest
}

type ArtifactRepository interface {
	ArtifactByID(ctx context.Context, id string) (Artifact, error)
	ArtifactsForUpload(context.Context, ArtifactScope, []string) (map[string]Artifact, error)
	LookupArtifacts(context.Context, []string) (map[string]Artifact, error)
	ArtifactPage(context.Context, ArtifactPosition) ([]Artifact, error)
	ExpireArtifacts(context.Context, []Artifact) error
	NotifyMaintenance()
}

// ArtifactScope is supplied by the owning worker, never by workflow data.
type ArtifactScope struct {
	RunGroupID        string
	DeviceExecutionID string
}

func (s ArtifactScope) Valid() bool {
	return ValidID(s.RunGroupID) && ValidID(s.DeviceExecutionID)
}

type UploadArtifact struct {
	ID, Filename, MediaType string
	ByteLength              int64
	Reader                  io.ReadCloser
}

type ArtifactUpload interface {
	Parts() []UploadArtifact
	PayloadBytes() int64
	ReleaseCommitted(context.Context) error
	Close() error
}

type ArtifactUploader interface {
	AcquireUpload(context.Context, ArtifactScope, []string) (ArtifactUpload, error)
}

type ArtifactPosition struct {
	CreatedAt int64
	ID        string
}

type ArtifactMaintainer interface {
	MaintainArtifacts(context.Context) (bool, error)
}
