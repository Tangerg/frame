package localfile_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/Tangerg/frame/internal/localfile"
	"github.com/Tangerg/frame/internal/testcheck"
)

func TestDirectoryLockExcludesAnotherOwnerUntilReleased(t *testing.T) {
	directory := t.TempDir()
	open := func() *os.Root {
		root, err := os.OpenRoot(directory)
		testcheck.NoError(t, err)
		t.Cleanup(func() { _ = root.Close() })
		return root
	}
	original, err := localfile.LockDirectory(open())
	testcheck.NoError(t, err)
	if competing, err := localfile.LockDirectory(open()); !errors.Is(err, localfile.ErrLocked) {
		if competing != nil {
			_ = competing.Close()
		}
		t.Fatalf("a second owner locked the held directory: %v", err)
	}
	testcheck.NoError(t, original.Close())
	next, err := localfile.LockDirectory(open())
	if err != nil {
		t.Fatalf("a released directory lock was not available: %v", err)
	}
	testcheck.NoError(t, next.Close())
}

func TestFileLockExcludesAnotherOwnerAndRefusesNonregularFiles(t *testing.T) {
	directory := t.TempDir()
	path := filepath.Join(directory, "state.lock")
	original, err := localfile.LockFile(path)
	testcheck.NoError(t, err)
	if competing, err := localfile.LockFile(path); !errors.Is(err, localfile.ErrLocked) {
		if competing != nil {
			_ = competing.Close()
		}
		t.Fatalf("a second owner locked the held file: %v", err)
	}
	testcheck.NoError(t, original.Close())
	if err := localfile.AdmitFile(path); err != nil {
		t.Fatalf("a released original file was refused: %v", err)
	}
	if _, err := localfile.LockFile(directory); err == nil || errors.Is(err, localfile.ErrLocked) {
		t.Fatalf("a directory was accepted or reported as contention: %v", err)
	}
}
