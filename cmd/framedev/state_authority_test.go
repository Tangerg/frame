package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/Tangerg/frame/internal/testcheck"
)

func TestTemporaryDevelopmentStateLeavesReplacementIntact(t *testing.T) {
	state, err := claimState("", t.TempDir(), "state-")
	testcheck.NoError(t, err)
	path := state.path
	original := path + "-original"
	testcheck.NoError(t, os.Rename(path, original))
	testcheck.NoError(t, os.Mkdir(path, 0o700))
	sentinel := filepath.Join(path, "successor")
	testcheck.NoError(t, os.WriteFile(sentinel, []byte("second owner"), 0o600))
	releaseErr := state.release(nil)
	content, err := os.ReadFile(sentinel)
	testcheck.NoError(t, err)
	testcheck.Equal(t, string(content), "second owner", "state release changed the replacement")
	testcheck.Error(t, releaseErr, "state release should report a changed path")
	testcheck.NoError(t, os.RemoveAll(path))
	testcheck.NoError(t, os.Rename(original, path))
	testcheck.NoError(t, state.release(nil))
	_, err = os.Stat(path)
	testcheck.ErrorIs(t, err, os.ErrNotExist, "retry should remove the original state")
}
