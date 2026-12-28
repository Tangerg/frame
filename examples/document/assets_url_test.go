package document

import (
	"bytes"
	"context"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/runtime/distribution"
	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

func TestModuleArtifactURLsPreserveLiteralFileNames(t *testing.T) {
	directory := t.TempDir()
	t.Cleanup(func() {
		_ = filepath.WalkDir(directory, func(path string, entry fs.DirEntry, err error) error {
			if err == nil && entry.IsDir() {
				return os.Chmod(path, 0o700)
			}
			return err
		})
	})
	admission := framehost.NewAdmission()
	store, err := distribution.Open(distribution.Config{
		Directory: filepath.Join(directory, "content"), Admission: admission,
		Trust:    func(context.Context, distribution.Source, distribution.Release) error { return nil },
		Retained: func(context.Context, framevalue.Digest) (bool, error) { return false, nil },
	})
	testcheck.NoError(t, err)
	t.Cleanup(func() { testcheck.Check(t, store.Close(context.Background())) })
	source := t.TempDir()
	manifest := distribution.Manifest{Package: "test.module-url", Version: "1"}
	for _, name := range []string{"preview#hash.js", "preview%20literal.js", "preview%escape.js"} {
		testcheck.NoError(t, os.WriteFile(filepath.Join(source, name), []byte(name), 0o600))
		manifest.Artifacts = append(manifest.Artifacts, distribution.Artifact{Path: name})
		manifest.Units = append(manifest.Units, distribution.Unit{ID: frame.UnitID(name), Profile: frame.BrowserJS, Module: &distribution.Module{Entry: name}})
	}
	var archive bytes.Buffer
	_, err = distribution.Build(t.Context(), source, manifest, &archive)
	testcheck.NoError(t, err)
	archivePath := filepath.Join(directory, "plugin.zip")
	testcheck.NoError(t, os.WriteFile(archivePath, archive.Bytes(), 0o600))
	lease, err := store.ImportArchive(t.Context(), archivePath, new(framevalue.Hash(archive.Bytes())), nil)
	testcheck.NoError(t, err)
	release := lease.Snapshot()
	testcheck.NoError(t, lease.Close())
	host, err := framehost.New(t.Context(), framehost.Config{Authority: admission})
	testcheck.NoError(t, err)
	t.Cleanup(func() { _, err := host.Close(context.Background()); testcheck.Check(t, err) })
	plugin, err := frame.Define(frame.Definition{Revision: release.Digest})
	testcheck.NoError(t, err)
	_, err = host.Install(t.Context(), framehost.InstallationConfig{ID: previewInstallationID, Plugin: plugin, Enabled: true})
	testcheck.NoError(t, err)
	app := App{&applicationState{content: store, host: host}}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _, err := app.artifact(r.Context(), strings.TrimPrefix(r.URL.Path, "/frame/artifacts/"))
		if err != nil {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(body)
	}))
	t.Cleanup(server.Close)
	for _, unit := range manifest.Units {
		t.Run(string(unit.ID), func(t *testing.T) {
			module, err := (moduleSource{store: store}).Module(t.Context(), framehost.UnitBinding{Source: frame.UnitRef{
				InstallationID: "preview", Release: release.Digest, UnitID: unit.ID,
			}})
			testcheck.NoError(t, err)
			response, err := server.Client().Get(server.URL + module.Path)
			testcheck.NoError(t, err)
			defer response.Body.Close()
			body, err := io.ReadAll(response.Body)
			if err != nil || response.StatusCode != http.StatusOK || string(body) != unit.Module.Entry {
				t.Fatalf("module URL changed the requested artifact: status=%d body=%q error=%v", response.StatusCode, body, err)
			}
		})
	}
}
