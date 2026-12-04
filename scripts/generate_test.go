package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/Tangerg/frame/internal/localfile"
	"github.com/Tangerg/frame/internal/testcheck"
)

func projectionDirectory(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	for _, path := range []string{"sdk/go/browser", "cmd/frame", "sdk/python/src/frame_sdk", "sdk/typescript/src/node"} {
		testcheck.NoError(t, os.MkdirAll(filepath.Join(root, path), localfile.PublicDirectoryMode))
	}
	for _, path := range []string{"sdk/typescript/package.json", "go.mod"} {
		data, err := os.ReadFile(filepath.Join("..", path))
		testcheck.NoError(t, err)
		testcheck.NoError(t, os.WriteFile(filepath.Join(root, path), data, localfile.PublicFileMode))
	}
	return root
}

func TestGenerationPreservesPreviousHardLinks(t *testing.T) {
	root := projectionDirectory(t)
	previous := filepath.Join(root, "previous.ts")
	testcheck.NoError(t, os.WriteFile(previous, []byte("previous protocol"), localfile.PublicFileMode))
	target := filepath.Join(root, "sdk/typescript/src/protocol.generated.ts")
	testcheck.NoError(t, os.Link(previous, target))
	testcheck.NoError(t, generate(root))
	data, err := os.ReadFile(previous)
	if err != nil || string(data) != "previous protocol" {
		t.Fatalf("generation changed the previous file through its hard link: %v", err)
	}
	data, err = os.ReadFile(target)
	if err != nil || string(data) == "previous protocol" {
		t.Fatalf("generation did not publish the new protocol: %v", err)
	}
}

func TestGenerationRejectsSymlinkTargets(t *testing.T) {
	root := projectionDirectory(t)
	previous := filepath.Join(root, "unrelated.ts")
	testcheck.NoError(t, os.WriteFile(previous, []byte("unrelated source"), localfile.PublicFileMode))
	target := filepath.Join(root, "sdk/typescript/src/protocol.generated.ts")
	testcheck.NoError(t, os.Symlink(previous, target))
	if err := generate(root); !errors.Is(err, os.ErrInvalid) {
		t.Fatalf("generation admitted a symlink target: %v", err)
	}
	data, err := os.ReadFile(previous)
	if err != nil || string(data) != "unrelated source" {
		t.Fatalf("generation changed unrelated source: %q, %v", data, err)
	}
}
