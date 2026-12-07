package author

import (
	"bytes"
	"context"
	"fmt"
	"path/filepath"

	"github.com/Tangerg/frame/sdk/go"
	"github.com/Tangerg/frame/sdk/go/distribution"
	"github.com/Tangerg/frame/sdk/go/host"
	"github.com/Tangerg/frame/sdk/go/value"
	"github.com/samber/lo"
)

const (
	MaxModuleBytes      = 16 << 20
	maxDeclarationBytes = 1 << 20
)

type Artifact struct {
	plugin       host.Plugin
	module       bytes.Reader
	moduleDigest value.Digest
}

func (a Artifact) Release() value.Digest { return a.plugin.Revision() }
func (a Artifact) Plugin() *host.Plugin  { return new(a.plugin) }

// ReadArtifact admits a self-contained browser bundle from a Frame source package.
// The project client is the Host application and stays outside the plugin release.
func ReadArtifact(ctx context.Context, directory string) (Artifact, error) {
	manifest, err := distribution.ReadSourceManifest(filepath.Join(directory, distribution.ManifestName), maxDeclarationBytes)
	if err != nil {
		return Artifact{}, err
	}
	if len(manifest.Artifacts) != 1 || manifest.Artifacts[0].Executable || len(manifest.Dependencies) != 0 {
		return Artifact{}, fmt.Errorf("%w: author project requires one self-contained module", frame.ErrInvalid)
	}
	entry := manifest.Artifacts[0].Path
	for _, unit := range manifest.Units {
		if unit.Profile != host.BrowserJS || unit.Module == nil || unit.Module.Entry != entry || len(unit.Module.Imports) != 0 || len(unit.Resources) != 0 || len(unit.RequestedCapabilities) != 0 {
			return Artifact{}, fmt.Errorf("%w: author unit %q requires a self-contained browser module", frame.ErrInvalid, unit.ID)
		}
	}
	captured, err := distribution.Capture(ctx, directory, manifest, distribution.Limits{MaxManifestBytes: maxDeclarationBytes, MaxExpandedBytes: MaxModuleBytes + maxDeclarationBytes})
	if err != nil {
		return Artifact{}, err
	}
	release := captured.Release()
	artifact := release.Manifest.Artifacts[0]
	if artifact.Size > MaxModuleBytes {
		return Artifact{}, frame.ErrCapacity
	}
	units := lo.Map(release.Manifest.Units, func(unit distribution.Unit, _ int) host.Unit { return host.Unit{Declaration: unit.Declaration()} })
	plugin, err := host.Define(host.Definition{Revision: release.Digest, Units: units})
	if err != nil {
		return Artifact{}, err
	}
	module, err := captured.Open(artifact.Path)
	if err != nil {
		return Artifact{}, err
	}
	return Artifact{plugin: *plugin, module: *module, moduleDigest: artifact.Digest}, nil
}
