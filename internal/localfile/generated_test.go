package localfile_test

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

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
