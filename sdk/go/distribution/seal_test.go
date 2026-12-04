package distribution

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/Tangerg/frame/internal/testcheck"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	"github.com/Tangerg/frame/sdk/go/value"
)

func TestNestedReleaseRetainsItsFinalSealWhenTheStoreReopens(t *testing.T) {
	files := []struct {
		path       string
		content    []byte
		executable bool
	}{
		{path: "assets/theme.css", content: []byte("body { color: blue; }\n")},
		{path: "bin/tools/render", content: []byte("#!/bin/sh\nexit 0\n"), executable: true},
	}
	source := t.TempDir()
	manifest := Manifest{Package: "test.theme", Version: "1.0.0"}
	unit := Unit{ID: "theme", Profile: "static-resource"}
	for _, file := range files {
		path := filepath.Join(source, filepath.FromSlash(file.path))
		testcheck.NoError(t, os.MkdirAll(filepath.Dir(path), privateDirectoryMode))
		artifact := Artifact{Path: file.path, Executable: file.executable}
		testcheck.NoError(t, os.WriteFile(path, file.content, artifact.fileMode(unsealedTree)))
		manifest.Artifacts = append(manifest.Artifacts, artifact)
		unit.Resources = append(unit.Resources, file.path)
	}
	manifest.Units = []Unit{unit}
	var archive bytes.Buffer
	if _, err := Build(t.Context(), source, manifest, &archive); err != nil {
		t.Fatal(err)
	}
	store := storeFixture(t, nil)
	release := installArchive(t, store, archive.Bytes())
	releasePath := filepath.Join(store.directory, release.Digest.String())
	original, err := os.Stat(releasePath)
	testcheck.NoError(t, err)
	testcheck.NoError(t, store.Close(t.Context()))
	reopened, err := Open(Config{Directory: store.directory, Admission: framehost.NewAdmission(), Trust: store.trust, Retained: store.retained})
	testcheck.NoError(t, err)
	defer reopened.Close(context.Background())
	lease, err := reopened.Acquire(t.Context(), release.Digest)
	testcheck.NoError(t, err)
	defer lease.Close()
	for _, file := range files {
		content, err := lease.Read(t.Context(), file.path)
		if err != nil || !bytes.Equal(content, file.content) {
			t.Fatalf("reopened artifact %s changed: %q, %v", file.path, content, err)
		}
	}
	err = filepath.WalkDir(releasePath, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		mode := sealedFileMode
		if entry.IsDir() {
			mode = sealedDirectoryMode
		} else if path == filepath.Join(releasePath, "bin", "tools", "render") {
			mode |= ownerExecuteBit
		}
		if info.Mode().Perm() != mode {
			t.Errorf("unsealed publication %s: mode=%o, want %o", path, info.Mode().Perm(), mode)
		}
		if path == releasePath && !os.SameFile(original, info) {
			t.Error("reopening replaced the original release directory")
		}
		return nil
	})
	testcheck.NoError(t, err)
}

func TestCachedArtifactDriftRequiresExplicitPublicationRepair(t *testing.T) {
	_, _, archive, _ := packageFixture(t)
	store := storeFixture(t, nil)
	release := installArchive(t, store, archive)
	path := filepath.Join(store.directory, release.Digest.String(), "theme.css")
	testcheck.NoError(t, os.Chmod(path, privateFileMode))
	lease, err := store.Acquire(t.Context(), release.Digest)
	if lease.Valid() {
		_ = lease.Close()
	}
	if !errors.Is(err, ErrIntegrity) {
		t.Fatalf("writable cached artifact was admitted: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != privateFileMode {
		t.Fatalf("acquire changed the cached artifact: %v", err)
	}
	file := filepath.Join(t.TempDir(), "original.zip")
	testcheck.NoError(t, os.WriteFile(file, archive, privateFileMode))
	imported, importErr := store.ImportArchive(t.Context(), file, new(value.Hash(archive)), nil)
	if imported.Valid() {
		defer imported.Close()
	}
	info, statErr := os.Stat(path)
	testcheck.NoError(t, statErr)
	t.Logf("reimport error=%v; final artifact mode=%o", importErr, info.Mode().Perm())
	if importErr != nil || info.Mode().Perm() != sealedFileMode {
		t.Fatal("successful cached import returned a mutable artifact as a sealed release")
	}
}
