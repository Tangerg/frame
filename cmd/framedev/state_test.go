package main

import (
	"errors"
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
	if _, err := claimState(path, "", "unused-"); !errors.Is(err, fs.ErrExist) {
		t.Fatalf("a second session claimed the empty state: %v", err)
	}
}

func TestProcessStateOutsideProjectIsNotCreated(t *testing.T) {
	project, outside := t.TempDir(), t.TempDir()
	path := filepath.Join(outside, "state")
	if _, err := claimState(path, project, "unused-"); err == nil {
		t.Error("claimed a process state directory outside the project")
	}
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("refused state directory was created: %v", err)
	}
}
