package localfile_test

import (
	"bytes"
	"errors"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"testing"

	"github.com/Tangerg/frame/internal/boundedio"
	"github.com/Tangerg/frame/internal/localfile"
	"github.com/Tangerg/frame/internal/testcheck"
)

func TestGeneratedFileReplacesTheDirectoryEntry(t *testing.T) {
	directory := t.TempDir()
	path := filepath.Join(directory, "generated.go")
	testcheck.NoError(t, localfile.WriteGenerated(path, []byte("original source")))
	previous := filepath.Join(directory, "previous.go")
	testcheck.NoError(t, os.Link(path, previous))
	testcheck.NoError(t, localfile.WriteGenerated(path, []byte("replacement source")))
	for _, file := range []struct {
		path string
		want string
	}{{path, "replacement source"}, {previous, "original source"}} {
		data, err := os.ReadFile(file.path)
		testcheck.NoError(t, err)
		if string(data) != file.want {
			t.Fatalf("%s = %q, want %q", file.path, data, file.want)
		}
	}
	info, err := os.Stat(path)
	testcheck.NoError(t, err)
	if info.Mode().Perm() != localfile.PublicFileMode {
		t.Fatalf("generated file mode = %v, want %v", info.Mode().Perm(), localfile.PublicFileMode)
	}
	entries, err := os.ReadDir(directory)
	testcheck.NoError(t, err)
	if len(entries) != 2 {
		t.Fatalf("publication left unexpected entries: %v", entries)
	}
}

func TestGeneratedFileRejectsNonregularTargets(t *testing.T) {
	for _, kind := range []string{"directory", "symlink"} {
		t.Run(kind, func(t *testing.T) {
			directory := t.TempDir()
			original := filepath.Join(directory, "original.go")
			testcheck.NoError(t, os.WriteFile(original, []byte("original source"), localfile.PublicFileMode))
			path := filepath.Join(directory, "generated.go")
			if kind == "directory" {
				testcheck.NoError(t, os.Mkdir(path, localfile.PublicDirectoryMode))
			} else if err := os.Symlink(original, path); err != nil {
				t.Fatal(err)
			}
			before, err := os.Lstat(path)
			testcheck.NoError(t, err)
			if err := localfile.WriteGenerated(path, []byte("replacement source")); !errors.Is(err, fs.ErrInvalid) {
				t.Fatalf("nonregular target rejection = %v, want invalid", err)
			}
			after, err := os.Lstat(path)
			testcheck.NoError(t, err)
			if !os.SameFile(before, after) {
				t.Fatal("rejected destination was replaced")
			}
			data, err := os.ReadFile(original)
			testcheck.NoError(t, err)
			if string(data) != "original source" {
				t.Fatalf("rejected publication changed original source: %q", data)
			}
			entries, err := os.ReadDir(directory)
			testcheck.NoError(t, err)
			if len(entries) != 2 {
				t.Fatalf("rejected publication left unexpected entries: %v", entries)
			}
		})
	}
}

func TestGeneratedFilePreservesStagingFailure(t *testing.T) {
	directory := t.TempDir()
	path := filepath.Join(directory, "missing", "generated.go")
	if err := localfile.WriteGenerated(path, []byte("source")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("staging error = %v, want not exist", err)
	}
	entries, err := os.ReadDir(directory)
	testcheck.NoError(t, err)
	if len(entries) != 0 {
		t.Fatalf("failed staging created unexpected entries: %v", entries)
	}
}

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

func TestReadRegularRefusesOnlyFilesBeyondItsLimit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "input")
	testcheck.NoError(t, os.WriteFile(path, []byte("four"), 0o600))
	for _, limit := range []int64{4, math.MaxInt64} {
		if data, err := localfile.ReadRegular(path, limit); err != nil || !bytes.Equal(data, []byte("four")) {
			t.Fatalf("limit %d changed admitted bytes to %q: %v", limit, data, err)
		}
	}
	if data, err := localfile.ReadRegular(path, 3); !errors.Is(err, boundedio.ErrTooLarge) || data != nil {
		t.Fatalf("file beyond its limit was not refused: %q %v", data, err)
	}
}
