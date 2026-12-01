package distribution

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	framehost "github.com/Tangerg/frame/host"
)

func TestWindowsStorePinsOriginalAuthority(t *testing.T) {
	directory := t.TempDir()
	store, err := Open(ownerConfig(directory))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closeStore(t, store) })
	if duplicate, err := Open(ownerConfig(directory)); !errors.Is(err, framehost.ErrInUse) || duplicate.Valid() {
		t.Fatalf("duplicate store acquired the original authority: %v", err)
	}
	if err := os.Remove(filepath.Join(directory, contentLockName)); err == nil {
		t.Fatal("active content lock was removed")
	}
	_, _, archive, _ := packageFixture(t)
	release := installArchive(t, store, archive)
	closeStore(t, store)
	reopened, err := Open(ownerConfig(directory))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closeStore(t, reopened) })
	if original, err := reopened.Inspect(t.Context(), release.Digest); err != nil || original.Digest != release.Digest {
		t.Fatalf("the original sealed archive did not survive reopen: %+v %v", original, err)
	}
}
