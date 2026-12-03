package localfile_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/Tangerg/frame/internal/localfile"
)

func TestDirectoryLockExcludesAnotherOwnerUntilReleased(t *testing.T) {
	directory := t.TempDir()
	open := func() *os.Root {
		root, err := os.OpenRoot(directory)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = root.Close() })
		return root
	}
	original, err := localfile.LockDirectory(open())
	if err != nil {
		t.Fatal(err)
	}
	if competing, err := localfile.LockDirectory(open()); !errors.Is(err, localfile.ErrLocked) {
		if competing != nil {
			_ = competing.Close()
		}
		t.Fatalf("a second owner locked the held directory: %v", err)
	}
	if err := original.Close(); err != nil {
		t.Fatal(err)
	}
	next, err := localfile.LockDirectory(open())
	if err != nil {
		t.Fatalf("a released directory lock was not available: %v", err)
	}
	if err := next.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestFileLockExcludesAnotherOwnerAndRefusesNonregularFiles(t *testing.T) {
	directory := t.TempDir()
	path := filepath.Join(directory, "state.lock")
	original, err := localfile.LockFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if competing, err := localfile.LockFile(path); !errors.Is(err, localfile.ErrLocked) {
		if competing != nil {
			_ = competing.Close()
		}
		t.Fatalf("a second owner locked the held file: %v", err)
	}
	if err := original.Close(); err != nil {
		t.Fatal(err)
	}
	if err := localfile.AdmitFile(path); err != nil {
		t.Fatalf("a released original file was refused: %v", err)
	}
	if _, err := localfile.LockFile(directory); err == nil || errors.Is(err, localfile.ErrLocked) {
		t.Fatalf("a directory was accepted or reported as contention: %v", err)
	}
}
