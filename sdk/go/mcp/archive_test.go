package mcp

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go"
	"github.com/Tangerg/frame/sdk/go/distribution"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	"github.com/Tangerg/frame/sdk/go/managed"
	"github.com/Tangerg/frame/sdk/go/sqlite"
	"github.com/Tangerg/frame/sdk/go/value"
)

// An extension-profile archive can be inspected offline, but installation also
// needs its registered driver to validate the executable shape, without launch.
func TestInstallToolArchive(t *testing.T) {
	ctx := t.Context()
	gate := framehost.NewAdmission()
	state, err := sqlite.Open(ctx, sqlite.Config{Path: filepath.Join(t.TempDir(), "state.db"), Admission: gate})
	testcheck.NoError(t, err)
	defer state.Close()
	client, err := managed.DialSupervisor(filepath.Join(t.TempDir(), "unused"))
	testcheck.NoError(t, err)
	host, err := framehost.New(ctx, framehost.Config{Authority: state})
	testcheck.NoError(t, err)
	defer host.Close(ctx)
	driver, err := managed.New(managed.Config{Supervisor: client, Host: host, Source: fixtureSource{}, CloseTimeout: time.Second, MaxFrameBytes: 1024, Protocol: Tools(ToolConfig{MaxCatalogPages: 1})})
	testcheck.NoError(t, err)
	store, err := distribution.Open(distribution.Config{Directory: t.TempDir(), Admission: gate, Trust: func(context.Context, distribution.Source, distribution.Release) error { return nil }, Retained: func(context.Context, value.Digest) (bool, error) { return false, nil }})
	testcheck.NoError(t, err)
	defer store.Close(ctx)
	root := t.TempDir()
	testcheck.NoError(t, os.WriteFile(filepath.Join(root, "backend"), []byte("fixture"), 0700))
	variant := distribution.Variant{OS: runtime.GOOS, Arch: runtime.GOARCH, Path: "backend"}
	for i, tc := range []struct {
		name     string
		variants []distribution.Variant
		want     error
	}{
		{"missing-entry", nil, frame.ErrInvalid},
		{"registered", []distribution.Variant{variant}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var archive bytes.Buffer
			manifest := distribution.Manifest{Package: "tools", Version: "1", Artifacts: []distribution.Artifact{{Path: "backend", Executable: true}}, Units: []distribution.Unit{{ID: "tools", Profile: driver.Profile(), Variants: tc.variants}}}
			if _, err := distribution.Build(ctx, root, manifest, &archive); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(t.TempDir(), "plugin.zip")
			testcheck.NoError(t, os.WriteFile(path, archive.Bytes(), 0600))
			digest := value.Hash(archive.Bytes())
			lease, err := store.ImportArchive(ctx, path, new(digest), nil)
			testcheck.NoError(t, err)
			defer func() {
				if err := errors.Join(lease.Close(), store.Remove(ctx, lease.Snapshot().Digest)); err != nil {
					t.Error(err)
				}
			}()
			config := distribution.Installation{ID: "tools", Enabled: true}
			if i == 0 {
				if _, err := lease.Install(ctx, host, config); !errors.Is(err, framehost.ErrUnavailable) {
					t.Fatalf("unregistered driver: %v", err)
				}
				testcheck.NoError(t, host.RegisterDriver(driver))
			}
			if _, err := lease.Install(ctx, host, config); !errors.Is(err, tc.want) {
				t.Fatalf("install: %v, want %v", err, tc.want)
			}
		})
	}
}
