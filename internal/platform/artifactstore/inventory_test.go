package artifactstore

import (
	"bytes"
	"errors"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
	xerror "github.com/A2MaTex/a2matex-runtime/pkg/x-error"
	"github.com/google/uuid"
)

func TestInventoryUsesFreshBoundedSafeScans(t *testing.T) {
	root := t.TempDir()
	store, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	var raw bytes.Buffer
	if err := png.Encode(&raw, image.NewRGBA(image.Rect(0, 0, 2, 3))); err != nil {
		t.Fatal(err)
	}
	for range constants.ArtifactEvictionBatch + 3 {
		if _, err := store.Stage(t.Context(), uuid.NewString(), raw.Bytes()); err != nil {
			t.Fatal(err)
		}
	}
	if runtime.GOOS != "windows" {
		external := filepath.Join(t.TempDir(), "outside.png")
		if err := os.WriteFile(external, []byte("private external bytes"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(external, filepath.Join(root, directoryName, uuid.NewString()+".png")); err != nil {
			t.Fatal(err)
		}
		if err := os.Link(external, filepath.Join(root, directoryName, uuid.NewString()+".png")); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		count := 0
		_, err := store.Scan(t.Context(), func(batch []FileEntry) error {
			if len(batch) > constants.ArtifactEvictionBatch {
				t.Fatal("unbounded inventory page")
			}
			count += len(batch)
			return nil
		})
		if err != nil || count != constants.ArtifactEvictionBatch+3 {
			t.Fatal("scan reused EOF or lost files", count, err)
		}
	}
}

func TestWindowsInventoryDefersRemovalOfOpenHandle(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("native Windows sharing semantics")
	}
	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	var raw bytes.Buffer
	if err := png.Encode(&raw, image.NewRGBA(image.Rect(0, 0, 2, 3))); err != nil {
		t.Fatal(err)
	}
	a, err := store.Stage(t.Context(), uuid.NewString(), raw.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	f, err := store.Read(a)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.RemoveFiles(t.Context(), a.ID); !errors.Is(err, xerror.ErrArtifactBusy) {
		f.Close()
		t.Fatal("open Windows handle not classified", err)
	}
	f.Close()
	if err := store.RemoveFiles(t.Context(), a.ID); err != nil {
		t.Fatal(err)
	}
	usage, err := store.Usage(t.Context(), a.ID)
	if err != nil || usage.Files != 0 {
		t.Fatal("file not removed after close", usage, err)
	}
}
