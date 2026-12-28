package author

import (
	"bytes"
	"context"
	"fmt"
	"path/filepath"

	"github.com/Tangerg/frame/runtime/distribution"
	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
	"github.com/samber/lo"
)

const (
	MaxModuleBytes      = 16 << 20
	maxDeclarationBytes = 1 << 20
)

type Artifact struct {
	plugin       frame.Plugin
	module       bytes.Reader
	moduleDigest framevalue.Digest
}

func (a Artifact) Release() framevalue.Digest { return a.plugin.Revision() }
func (a Artifact) Plugin() *frame.Plugin      { return new(a.plugin) }

// ReadArtifact reads the built bundle of an author project. It must be one
// self-contained browser module.
func ReadArtifact(ctx context.Context, directory string) (Artifact, error) {
	manifest, err := distribution.ReadSourceManifest(filepath.Join(directory, distribution.ManifestName), maxDeclarationBytes)
	if err != nil {
		return Artifact{}, err
	}
	if len(manifest.Artifacts) != 1 || manifest.Artifacts[0].Executable || len(manifest.Dependencies) != 0 {
		return Artifact{}, fmt.Errorf("%w: %s must have one artifact, which is the module, and no dependencies", frame.ErrInvalid, distribution.ManifestName)
	}
	entry := manifest.Artifacts[0].Path
	for _, unit := range manifest.Units {
		if unit.Profile != frame.BrowserJS || unit.Module == nil || unit.Module.Entry != entry || len(unit.Module.Imports) != 0 || len(unit.Resources) != 0 || len(unit.RequestedCapabilities) != 0 {
			return Artifact{}, fmt.Errorf("%w: the unit %s must have the profile %s and the module %s, without module imports, resources and requested capabilities", frame.ErrInvalid, unit.ID, frame.BrowserJS, entry)
		}
	}
	captured, err := distribution.Capture(ctx, directory, manifest, distribution.Limits{MaxManifestBytes: maxDeclarationBytes, MaxExpandedBytes: MaxModuleBytes + maxDeclarationBytes})
	if err != nil {
		return Artifact{}, err
	}
	release := captured.Release()
	artifact := release.Manifest.Artifacts[0]
	if artifact.Size > MaxModuleBytes {
		return Artifact{}, fmt.Errorf("%w: the module %s has %d bytes; the limit is %d", frame.ErrCapacity, artifact.Path, artifact.Size, MaxModuleBytes)
	}
	units := lo.Map(release.Manifest.Units, func(unit distribution.Unit, _ int) frame.Unit { return frame.Unit{Declaration: unit.Declaration()} })
	plugin, err := frame.Define(frame.Definition{Revision: release.Digest, Units: units})
	if err != nil {
		return Artifact{}, err
	}
	module, err := captured.Open(artifact.Path)
	if err != nil {
		return Artifact{}, err
	}
	return Artifact{plugin: *plugin, module: *module, moduleDigest: artifact.Digest}, nil
}
