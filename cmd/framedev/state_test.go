package main

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/Tangerg/frame/internal/testcheck"
)

func TestExplicitStateIsClaimedOnCreation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state")
	state, err := claimState(path, "", "unused-")
	testcheck.NoError(t, err)
	if state.temporary {
		t.Fatal("explicit state must be retained")
	}
	_, err = claimState(path, "", "unused-")
	testcheck.ErrorIs(t, err, fs.ErrExist, "a second session claimed the empty state")
}

func TestProcessStateOutsideProjectIsNotCreated(t *testing.T) {
	project, outside := t.TempDir(), t.TempDir()
	path := filepath.Join(outside, "state")
	if _, err := claimState(path, project, "unused-"); err == nil {
		t.Error("claimed a process state directory outside the project")
	}
	_, err := os.Stat(path)
	testcheck.ErrorIs(t, err, fs.ErrNotExist, "refused state directory was created")
}
