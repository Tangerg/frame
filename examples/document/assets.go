package document

import (
	"bytes"
	"context"
	"embed"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/Tangerg/frame/runtime/browser"
	"github.com/Tangerg/frame/runtime/distribution"
	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

//go:embed assets/preview.js assets/theme.css
var assets embed.FS

const (
	artifactPathPrefix                  = "/frame/artifacts/"
	previewPackageName                  = "example.document-preview"
	previewPackageVersion               = "2"
	previewModulePath                   = "preview.js"
	previewUnitID          frame.UnitID = "preview"
	previewExportName                   = "preview"
	themeUnitID            frame.UnitID = "theme"
	themeExportName                     = "theme"
	themeResourcePath                   = "theme.css"
	defaultPreviewPriority              = 10
)

func buildPreview(ctx context.Context, store distribution.Store, contracts Contracts, authorize func(framevalue.Digest)) (distribution.Lease, error) {
	directory, err := os.MkdirTemp("", "frame-document-package-")
	if err != nil {
		return distribution.Lease{}, err
	}
	defer os.RemoveAll(directory)
	module, err := assets.ReadFile("assets/" + previewModulePath)
	if err != nil {
		return distribution.Lease{}, err
	}
	declaration, err := json.Marshal(struct {
		UnitID   frame.UnitID      `json:"unitId"`
		Export   string            `json:"export"`
		Point    frame.ContractRef `json:"point"`
		Metadata PreviewMetadata   `json:"metadata"`
	}{previewUnitID, previewExportName, contracts.Previews.Ref(), PreviewMetadata{Format: "html", Priority: defaultPreviewPriority}})
	if err != nil {
		return distribution.Lease{}, err
	}
	module = slices.Concat([]byte("const published = Object.freeze("), declaration, []byte(");\n"), module)
	if err := os.WriteFile(filepath.Join(directory, previewModulePath), module, privateFileMode); err != nil {
		return distribution.Lease{}, err
	}
	theme, err := assets.ReadFile("assets/" + themeResourcePath)
	if err != nil {
		return distribution.Lease{}, err
	}
	if err := os.WriteFile(filepath.Join(directory, themeResourcePath), theme, privateFileMode); err != nil {
		return distribution.Lease{}, err
	}
	manifest := distribution.Manifest{
		Package:   previewPackageName,
		Version:   previewPackageVersion,
		Artifacts: []distribution.Artifact{{Path: previewModulePath}, {Path: themeResourcePath}},
		Units: []distribution.Unit{
			{ID: previewUnitID, Profile: frame.BrowserJS, Exports: []distribution.Export{{ExportDeclaration: frame.ExportDeclaration{Name: previewExportName, Contract: contracts.Previews.Ref()}}}, Module: &distribution.Module{Entry: previewModulePath}},
			{ID: themeUnitID, Profile: frame.StaticResource, Exports: []distribution.Export{{ExportDeclaration: frame.ExportDeclaration{Name: themeExportName, Contract: contracts.Theme.Ref()}}}, Resources: []string{themeResourcePath}},
		},
	}
	var archive bytes.Buffer
	if _, err := distribution.Build(ctx, directory, manifest, &archive); err != nil {
		return distribution.Lease{}, err
	}
	path := filepath.Join(directory, "preview.zip")
	if err := os.WriteFile(path, archive.Bytes(), privateFileMode); err != nil {
		return distribution.Lease{}, err
	}
	digest := framevalue.Hash(archive.Bytes())
	authorize(digest)
	return store.ImportArchive(ctx, path, &digest, nil)
}

func previewDefinition(release distribution.Release) (*frame.Plugin, error) {
	units := make([]frame.Unit, 0, len(release.Manifest.Units))
	for _, unit := range release.Manifest.Units {
		if len(unit.Imports) != 0 {
			return nil, errors.New("document: the preview must not have imports")
		}
		units = append(units, frame.Unit{Declaration: unit.Declaration()})
	}
	return frame.Define(frame.Definition{Revision: release.Digest, Units: units})
}

type moduleSource struct{ store distribution.Store }

func (s moduleSource) Module(ctx context.Context, binding framehost.UnitBinding) (browser.Artifact, error) {
	release, err := s.store.Inspect(ctx, binding.Source.Release)
	if err != nil {
		return browser.Artifact{}, err
	}
	unit, found := release.Manifest.Unit(binding.Source.UnitID)
	if !found || unit.Profile != frame.BrowserJS || unit.Module == nil {
		return browser.Artifact{}, fmt.Errorf("%w: the release %s has no browser module for the unit %s", framehost.ErrUnavailable, release.Digest, binding.Source.UnitID)
	}
	artifact, _ := release.Manifest.Artifact(unit.Module.Entry)
	location := url.URL{Path: artifactPathPrefix + release.Digest.String() + "/" + artifact.Path}
	return browser.Artifact{Path: location.String(), Digest: artifact.Digest}, nil
}

func (a App) artifact(ctx context.Context, path string) ([]byte, string, error) {
	release, name, found := strings.Cut(path, "/")
	preview, err := a.previewInstallation()
	if !found || err != nil || release != preview.Release.String() {
		return nil, "", noArtifact(path)
	}
	lease, err := a.content.Acquire(ctx, preview.Release)
	if err != nil {
		return nil, "", err
	}
	defer lease.Close()
	if _, found := lease.Snapshot().Manifest.Artifact(name); !found {
		return nil, "", noArtifact(path)
	}
	data, err := lease.Read(ctx, name)
	if err != nil {
		return nil, "", err
	}
	contentType := "application/octet-stream"
	if strings.HasSuffix(name, ".js") {
		contentType = "text/javascript; charset=utf-8"
	} else if strings.HasSuffix(name, ".css") {
		contentType = "text/css; charset=utf-8"
	}
	return data, contentType, nil
}

func noArtifact(path string) error {
	return fmt.Errorf("document: no installed release contains %s: %w", path, fs.ErrNotExist)
}
