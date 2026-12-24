// Package distribution builds, verifies and stores immutable plugin releases.
package distribution

import (
	json "encoding/json/v2"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
	"github.com/samber/lo"
)

const ManifestName = "manifest.json"

var (
	ErrIntegrity = errors.New("distribution: the content is damaged or changed")
	ErrUntrusted = errors.New("distribution: the release is not trusted")
)

type Artifact struct {
	Path       string            `json:"path"`
	Digest     framevalue.Digest `json:"digest"`
	Size       int64             `json:"size"`
	Executable bool              `json:"executable,omitzero"`
}

type RuntimeReference struct {
	Name    string            `json:"name"`
	Version string            `json:"version"`
	Digest  framevalue.Digest `json:"digest"`
}

type Variant struct {
	OS      string            `json:"os"`
	Arch    string            `json:"arch"`
	Path    string            `json:"path"`
	Runtime *RuntimeReference `json:"runtime,omitempty"`
}

type ModuleImport struct {
	Specifier string               `json:"specifier"`
	Path      string               `json:"path,omitempty"`
	Shared    *HostModuleReference `json:"shared,omitempty"`
}

// HostModuleReference resolves an import to a module that the host provides.
// Profile names the set of host modules; it does not pin their content.
type HostModuleReference struct {
	Profile string `json:"profile"`
}

type Module struct {
	Entry   string         `json:"entry"`
	Imports []ModuleImport `json:"imports,omitempty"`
}

// Export may carry Metadata only if its contract is a Point.
type Export struct {
	frame.ExportDeclaration
	Metadata framevalue.JSON `json:"metadata,omitzero"`
}

type Unit struct {
	ID                    frame.UnitID              `json:"id"`
	Profile               frame.Profile             `json:"profile"`
	Imports               []frame.ImportRequirement `json:"imports,omitempty"`
	Exports               []Export                  `json:"exports,omitempty"`
	Variants              []Variant                 `json:"variants,omitempty"`
	Module                *Module                   `json:"module,omitempty"`
	Resources             []string                  `json:"resources,omitempty"`
	RequestedCapabilities []string                  `json:"requestedCapabilities,omitempty"`
}

type Manifest struct {
	Package             string              `json:"package"`
	Version             string              `json:"version"`
	Artifacts           []Artifact          `json:"artifacts"`
	AdditionalContracts []frame.ContractRef `json:"additionalContracts,omitempty"`
	Units               []Unit              `json:"units"`
	Dependencies        []Dependency        `json:"dependencies,omitempty"`
}

func (m Manifest) Unit(id frame.UnitID) (Unit, bool) {
	index := slices.IndexFunc(m.Units, func(unit Unit) bool { return unit.ID == id })
	if index < 0 {
		return Unit{}, false
	}
	return m.Units[index], true
}

func (m Manifest) Artifact(path string) (Artifact, bool) {
	index := slices.IndexFunc(m.Artifacts, func(artifact Artifact) bool { return artifact.Path == path })
	if index < 0 {
		return Artifact{}, false
	}
	return m.Artifacts[index], true
}

type Dependency struct {
	Package string            `json:"package"`
	Release framevalue.Digest `json:"release"`
}

func parseRelease(data []byte) (Release, error) {
	var manifest Manifest
	if err := framevalue.DecodeValue(data, &manifest, "manifest"); err != nil {
		return Release{}, fmt.Errorf("%w: %w", frame.ErrInvalid, err)
	}
	canonical, err := manifest.Canonical()
	if err != nil {
		return Release{}, err
	}
	return releaseFromCanonicalManifest(canonical)
}

func releaseFromCanonicalManifest(document framevalue.JSON) (Release, error) {
	var manifest Manifest
	if err := json.Unmarshal(document.Bytes(), &manifest); err != nil {
		return Release{}, fmt.Errorf("distribution: decode the canonical manifest: %w", err)
	}
	return Release{Digest: document.Digest(), Manifest: manifest}, nil
}

func validateDependencies(dependencies []Dependency) error {
	seen := map[string]struct{}{}
	for _, dependency := range dependencies {
		if err := frame.ValidateName("dependency", dependency.Package); err != nil {
			return err
		}
		if err := dependency.Release.Validate(); err != nil {
			return fmt.Errorf("%w: dependency %s: %w", frame.ErrInvalid, dependency.Package, err)
		}
		if _, ok := seen[dependency.Package]; ok {
			return fmt.Errorf("%w: the manifest has the dependency %s twice", frame.ErrInvalid, dependency.Package)
		}
		seen[dependency.Package] = struct{}{}
	}
	return nil
}

func (m Manifest) Validate() error {
	if err := frame.ValidateName("package", m.Package); err != nil {
		return err
	}
	if err := frame.ValidateName("version", m.Version); err != nil {
		return err
	}
	if err := validateDependencies(m.Dependencies); err != nil {
		return err
	}
	artifacts, err := indexArtifacts(m.Artifacts)
	if err != nil {
		return err
	}
	contracts := make(releaseContracts)
	units := make(map[frame.UnitID]bool, len(m.Units))
	for _, unit := range m.Units {
		if units[unit.ID] {
			return fmt.Errorf("%w: the manifest has the unit %s twice", frame.ErrInvalid, unit.ID)
		}
		if err := unit.validate(contracts, artifacts); err != nil {
			return fmt.Errorf("unit %.64q: %w", unit.ID, err)
		}
		units[unit.ID] = true
	}
	for _, ref := range m.AdditionalContracts {
		if err := ref.Validate(); err != nil {
			return err
		}
		if _, exists := contracts[ref.Key()]; exists {
			return fmt.Errorf("%w: additionalContracts repeats the contract %s", frame.ErrInvalid, ref)
		}
		contracts[ref.Key()] = ref
	}
	return nil
}

func indexArtifacts(declared []Artifact) (map[string]Artifact, error) {
	artifacts := make(map[string]Artifact, len(declared))
	paths := reservedMetadataPaths()
	for _, artifact := range declared {
		if err := paths.admit(artifact.Path, fileEntry); err != nil {
			return nil, err
		}
		if err := artifact.Digest.Validate(); err != nil {
			return nil, fmt.Errorf("%w: artifact %s: %w", frame.ErrInvalid, artifact.Path, err)
		}
		if artifact.Size < 0 {
			return nil, fmt.Errorf("%w: artifact %s has a negative size", frame.ErrInvalid, artifact.Path)
		}
		artifacts[artifact.Path] = artifact
	}
	return artifacts, nil
}

type releaseContracts map[frame.ContractKey]frame.ContractRef

func (c releaseContracts) reference(ref frame.ContractRef) error {
	key := ref.Key()
	if prior, ok := c[key]; ok && prior != ref {
		return fmt.Errorf("%w: the manifest has two different contracts %s", frame.ErrInvalid, ref)
	}
	c[key] = ref
	return nil
}

func (u Unit) Declaration() frame.UnitDeclaration {
	d := frame.UnitDeclaration{ID: u.ID, Profile: u.Profile, Imports: frame.DeclareImports(u.Imports)}
	if u.Exports != nil {
		d.Exports = lo.Map(u.Exports, func(export Export, _ int) frame.ExportDeclaration { return export.ExportDeclaration })
	}
	return d
}

func (u Unit) validate(contracts releaseContracts, artifacts map[string]Artifact) error {
	if err := u.Declaration().Validate(); err != nil {
		return err
	}
	if err := u.validateContracts(contracts); err != nil {
		return err
	}
	if err := u.validateVariants(artifacts); err != nil {
		return err
	}
	if u.Module != nil {
		if err := u.Module.validate(artifacts); err != nil {
			return err
		}
	}
	for _, resource := range u.Resources {
		if _, exists := artifacts[resource]; !exists {
			return notAnArtifact(resource)
		}
	}
	for _, capability := range u.RequestedCapabilities {
		if err := frame.ValidateName("capability", capability); err != nil {
			return err
		}
	}
	_, err := u.profileShape()
	return err
}

func (u Unit) validateContracts(contracts releaseContracts) error {
	for _, imported := range u.Imports {
		if err := contracts.reference(imported.Contract); err != nil {
			return err
		}
	}
	for _, export := range u.Exports {
		if err := contracts.reference(export.Contract); err != nil {
			return err
		}
		if export.Metadata != (framevalue.JSON{}) && export.Contract.Kind != frame.PointKind {
			return fmt.Errorf("%w: export %s has metadata, which only a point can have", frame.ErrInvalid, export.Name)
		}
	}
	return nil
}

func (u Unit) validateVariants(artifacts map[string]Artifact) error {
	targets := map[[2]string]struct{}{}
	for _, variant := range u.Variants {
		if err := frame.ValidateName("os", variant.OS); err != nil {
			return err
		}
		if err := frame.ValidateName("arch", variant.Arch); err != nil {
			return err
		}
		artifact, exists := artifacts[variant.Path]
		if !exists {
			return notAnArtifact(variant.Path)
		}
		if variant.Runtime == nil && !artifact.Executable {
			return fmt.Errorf("%w: the program %s must be an executable artifact or name a runtime", frame.ErrInvalid, variant.Path)
		}
		if variant.Runtime != nil {
			if err := variant.Runtime.validate(); err != nil {
				return err
			}
		}
		key := [2]string{variant.OS, variant.Arch}
		if _, exists := targets[key]; exists {
			return fmt.Errorf("%w: there are two variants for %s/%s", frame.ErrInvalid, variant.OS, variant.Arch)
		}
		targets[key] = struct{}{}
	}
	return nil
}

func (m Module) validate(artifacts map[string]Artifact) error {
	if _, exists := artifacts[m.Entry]; !exists {
		return notAnArtifact(m.Entry)
	}
	specifiers := map[string]struct{}{}
	for _, imported := range m.Imports {
		if err := frame.ValidateName("import specifier", imported.Specifier); err != nil {
			return err
		}
		if (imported.Path == "") == (imported.Shared == nil) {
			return fmt.Errorf("%w: the import %q needs either a path or a shared module", frame.ErrInvalid, imported.Specifier)
		}
		if _, exists := specifiers[imported.Specifier]; exists {
			return fmt.Errorf("%w: the module has the import %q twice", frame.ErrInvalid, imported.Specifier)
		}
		specifiers[imported.Specifier] = struct{}{}
		if imported.Shared != nil {
			if err := frame.ValidateName("profile of a shared module", imported.Shared.Profile); err != nil {
				return err
			}
		} else if _, exists := artifacts[imported.Path]; !exists {
			return notAnArtifact(imported.Path)
		}
	}
	return nil
}

func (u Unit) ValidateProcessEntry() error {
	if len(u.Variants) == 0 || u.Module != nil {
		return fmt.Errorf("%w: a process unit has variants and no module", frame.ErrInvalid)
	}
	if err := u.Declaration().RequirePortable(); err != nil {
		return fmt.Errorf("%w: %w", frame.ErrInvalid, err)
	}
	return nil
}

func (u Unit) profileShape() (bool, error) {
	switch u.Profile {
	case frame.LocalProcess:
		return true, u.ValidateProcessEntry()
	case frame.BrowserJS:
		if u.Module == nil || len(u.Variants) != 0 {
			return true, fmt.Errorf("%w: a browser unit has a module and no variants", frame.ErrInvalid)
		}
	case frame.StaticResource:
		for _, export := range u.Exports {
			if export.Contract.Mode != frame.NativeMode {
				return true, fmt.Errorf("%w: export %s of a static-resource unit must be native", frame.ErrInvalid, export.Name)
			}
		}
		if len(u.Resources) == 0 || u.Module != nil || len(u.Variants) != 0 || len(u.Imports) != 0 {
			return true, fmt.Errorf("%w: a static-resource unit has resources, and no imports, module or variants", frame.ErrInvalid)
		}
	case frame.NativeGo:
		if u.Module != nil || len(u.Variants) != 0 {
			return true, fmt.Errorf("%w: a native-go unit has no module and no variants, because the application supplies its code", frame.ErrInvalid)
		}
	default:
		return false, nil
	}
	return true, nil
}

// Canonical sorts the artifacts. Any other order is part of the release's
// identity.
func (m Manifest) Canonical() (framevalue.JSON, error) {
	if err := m.Validate(); err != nil {
		return framevalue.JSON{}, err
	}
	m.Artifacts = sortedArtifacts(m.Artifacts)
	return framevalue.EncodeJSON(m)
}

// Identity is the release digest. It covers the artifacts through their
// digests.
func (m Manifest) Identity() (framevalue.Digest, error) {
	canonical, err := m.Canonical()
	return canonical.Digest(), err
}

func sortedArtifacts(artifacts []Artifact) []Artifact {
	return slices.SortedFunc(slices.Values(artifacts), func(a, b Artifact) int { return strings.Compare(a.Path, b.Path) })
}

func (r RuntimeReference) validate() error {
	if err := frame.ValidateName("runtime", r.Name); err != nil {
		return err
	}
	if err := frame.ValidateName("runtime version", r.Version); err != nil {
		return err
	}
	if err := r.Digest.Validate(); err != nil {
		return fmt.Errorf("%w: runtime %s: %w", frame.ErrInvalid, r.Name, err)
	}
	return nil
}

func notAnArtifact(path string) error {
	return fmt.Errorf("%w: the manifest does not list %q under artifacts", frame.ErrInvalid, path)
}
