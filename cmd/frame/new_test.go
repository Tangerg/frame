package main

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go"
)

func TestNewRefusesExistingAuthorDirectory(t *testing.T) {
	directory := t.TempDir()
	file := filepath.Join(directory, "plugins.go")
	original := []byte("author-owned implementation")
	testcheck.NoError(t, os.WriteFile(file, original, 0600))
	err := runNew([]string{"--out", directory, "--module", "example.org/plugin"}, io.Discard)
	if !errors.Is(err, os.ErrExist) {
		t.Fatalf("existing author project was admitted: %v", err)
	}
	got, err := os.ReadFile(file)
	if err != nil || !bytes.Equal(got, original) {
		t.Fatalf("author source was changed: %q, %v", got, err)
	}
}

func TestNewRejectsModuleInjectionBeforeCreatingDirectory(t *testing.T) {
	for _, module := range []string{"example.org/plugin\nreplace x => y", "../plugin", "example.org/../plugin", "example.org/plugin;command", "Example.org/plugin", "example.org/plugin/v1", "example.org/CON", artifactModule} {
		directory := filepath.Join(t.TempDir(), "plugin")
		err := runNew([]string{"--out", directory, "--module", module}, io.Discard)
		if !errors.Is(err, frame.ErrInvalid) {
			t.Fatalf("invalid module path was admitted: %q, %v", module, err)
		}
		if _, err := os.Stat(directory); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("invalid input created a project: %v", err)
		}
	}
}

func TestNewRejectsNoncanonicalDependencyBeforeCreatingDirectory(t *testing.T) {
	for _, version := range []string{"v0.01.0", "v0.5.0-alpha..1", "v0.5", "v1.0.0", "v0.5.0+metadata"} {
		directory := filepath.Join(t.TempDir(), "plugin")
		err := runNew([]string{"--out", directory, "--module", "example.org/plugin", "--version", version}, io.Discard)
		if !errors.Is(err, frame.ErrInvalid) {
			t.Fatalf("invalid dependency version was admitted: %q, %v", version, err)
		}
		if _, err := os.Stat(directory); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("invalid version created a project: %v", err)
		}
	}
}
