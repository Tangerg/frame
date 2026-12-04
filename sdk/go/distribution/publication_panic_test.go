package distribution

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go/value"
)

func TestCachedTrustPanicLeavesContentUnclaimed(t *testing.T) {
	_, _, archive, _ := packageFixture(t)
	store := storeFixture(t, nil)
	release := installArchive(t, store, archive)
	file := filepath.Join(t.TempDir(), "plugin.zip")
	testcheck.NoError(t, os.WriteFile(file, archive, privateFileMode))
	refusal := errors.New("cached trust panicked")
	checks := 0
	store.trust = func(context.Context, Source, Release) error {
		checks++
		panic(refusal)
	}
	func() {
		defer func() {
			if cause := recover(); cause != refusal {
				t.Errorf("original trust panic = %v", cause)
			}
		}()
		_, _ = store.ImportArchive(t.Context(), file, new(value.Hash(archive)), nil)
	}()
	if checks != 1 {
		t.Fatalf("publisher checks: got %d, want 1", checks)
	}
	if err := store.Remove(t.Context(), release.Digest); err != nil {
		t.Fatalf("trust panic leaked its private lease: %v", err)
	}
}
