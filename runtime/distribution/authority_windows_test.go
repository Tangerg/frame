package distribution

import (
	"errors"
	"testing"

	"github.com/Tangerg/frame/internal/testcheck"
	framehost "github.com/Tangerg/frame/runtime/host"
)

func TestWindowsStorePinsOriginalAuthority(t *testing.T) {
	directory := t.TempDir()
	store, err := Open(ownerConfig(directory))
	testcheck.NoError(t, err)
	t.Cleanup(func() { closeStore(t, store) })
	if duplicate, err := Open(ownerConfig(directory)); !errors.Is(err, framehost.ErrInUse) || duplicate.Valid() {
		t.Fatalf("duplicate store acquired the original authority: %v", err)
	}
	_, _, archive, _ := packageFixture(t)
	release := installArchive(t, store, archive)
	closeStore(t, store)
	reopened, err := Open(ownerConfig(directory))
	testcheck.NoError(t, err)
	t.Cleanup(func() { closeStore(t, reopened) })
	if original, err := reopened.Inspect(t.Context(), release.Digest); err != nil || original.Digest != release.Digest {
		t.Fatalf("the original sealed archive did not survive reopen: %+v %v", original, err)
	}
}
