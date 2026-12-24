package frame

import (
	"cmp"
	"fmt"
	"slices"

	framevalue "github.com/Tangerg/frame/sdk/go/value"
	"github.com/samber/lo"
)

type ReleaseRef struct {
	InstallationID InstallationID    `json:"installationId"`
	Release        framevalue.Digest `json:"release"`
}

func (r ReleaseRef) Validate() error {
	if err := r.InstallationID.Validate(); err != nil {
		return err
	}
	if err := r.Release.Validate(); err != nil {
		return fmt.Errorf("%w: release of installation %s: %w", ErrInvalid, r.InstallationID, err)
	}
	return nil
}

func (r ReleaseRef) compare(other ReleaseRef) int {
	return cmp.Or(cmp.Compare(r.InstallationID, other.InstallationID), r.Release.Compare(other.Release))
}

// CompactReleases sorts releases and drops repeats.
func CompactReleases(values []ReleaseRef) []ReleaseRef {
	result := slices.Clone(values)
	slices.SortFunc(result, ReleaseRef.compare)
	return slices.Compact(result)
}

type UnitRef struct {
	ReleaseRef
	UnitID UnitID `json:"unitId"`
}

func (r UnitRef) Validate() error {
	if err := r.ReleaseRef.Validate(); err != nil {
		return err
	}
	return r.UnitID.Validate()
}

func (r UnitRef) String() string { return r.InstallationID.String() + "/" + r.UnitID.String() }

func (r UnitRef) Compare(other UnitRef) int {
	return cmp.Or(r.ReleaseRef.compare(other.ReleaseRef), cmp.Compare(r.UnitID, other.UnitID))
}

func (r UnitRef) Export(name string, contract ContractRef) ExportRef {
	return ExportRef{UnitRef: r, Export: name, Contract: contract}
}

type ExportRef struct {
	UnitRef
	Export   string      `json:"export"`
	Contract ContractRef `json:"contract"`
}

func (r ExportRef) Validate() error {
	if err := r.UnitRef.Validate(); err != nil {
		return err
	}
	if err := ValidateName("export name", r.Export); err != nil {
		return err
	}
	return r.Contract.Validate()
}

func (r ExportRef) String() string { return r.UnitRef.String() + "/" + r.Export }

func (r ExportRef) Compare(other ExportRef) int {
	return cmp.Or(r.UnitRef.Compare(other.UnitRef), cmp.Compare(r.Export, other.Export))
}

type ImportRequirement struct {
	Slot     string      `json:"slot"`
	Contract ContractRef `json:"contract"`
	Optional bool        `json:"optional"`
}

func (r ImportRequirement) Validate() error {
	if err := ValidateName("import slot", r.Slot); err != nil {
		return err
	}
	return r.Contract.Validate()
}

// ImportDeclaration can fix the providers of a slot. A nil Fixed leaves
// selection open. An empty Fixed leaves an optional slot without a provider.
type ImportDeclaration struct {
	ImportRequirement
	Fixed []ExportRef `json:"fixed,omitzero"`
}

func DeclareImports(requirements []ImportRequirement) []ImportDeclaration {
	if requirements == nil {
		return nil
	}
	return lo.Map(requirements, func(r ImportRequirement, _ int) ImportDeclaration { return ImportDeclaration{ImportRequirement: r} })
}

func (d ImportDeclaration) Validate() error {
	if err := d.ImportRequirement.Validate(); err != nil {
		return err
	}
	if d.Fixed != nil {
		return d.ValidateProviders(d.Fixed)
	}
	return nil
}

func (d ImportDeclaration) equal(other ImportDeclaration) bool {
	return d.ImportRequirement == other.ImportRequirement && (d.Fixed == nil) == (other.Fixed == nil) && slices.Equal(d.Fixed, other.Fixed)
}

var (
	ErrRequiredProvider   = fmt.Errorf("%w: a required import has no provider", ErrInvalid)
	ErrServiceCardinality = fmt.Errorf("%w: a service import has more than one provider", ErrInvalid)
)

// ValidateProviders accepts an empty set only for an optional slot.
func (d ImportRequirement) ValidateProviders(providers []ExportRef) error {
	if !d.Optional && len(providers) == 0 {
		return ErrRequiredProvider
	}
	if d.Contract.Kind == ServiceKind && len(providers) > 1 {
		return ErrServiceCardinality
	}
	seen := make(map[ExportRef]bool, len(providers))
	for _, provider := range providers {
		if err := provider.Validate(); err != nil {
			return err
		}
		if provider.Contract != d.Contract {
			return fmt.Errorf("%w: import %s needs contract %s, but provider %s has a different one, %s", ErrContractMismatch, d.Slot, d.Contract, provider, provider.Contract)
		}
		if seen[provider] {
			return fmt.Errorf("%w: import %s has provider %s twice", ErrInvalid, d.Slot, provider)
		}
		seen[provider] = true
	}
	return nil
}

type ExportDeclaration struct {
	Name     string      `json:"name"`
	Contract ContractRef `json:"contract"`
}

// UnitDeclaration describes one unit of a release. The imports it does not
// fix are resolved when a binding is planned.
type UnitDeclaration struct {
	ID      UnitID              `json:"id"`
	Profile Profile             `json:"profile"`
	Imports []ImportDeclaration `json:"imports"`
	Exports []ExportDeclaration `json:"exports"`
}

func (d UnitDeclaration) Clone() UnitDeclaration {
	d.Imports = slices.Clone(d.Imports)
	d.Exports = slices.Clone(d.Exports)
	for i := range d.Imports {
		d.Imports[i].Fixed = slices.Clone(d.Imports[i].Fixed)
	}
	return d
}

func (d UnitDeclaration) ImportSlot(slot string) (ImportDeclaration, bool) {
	return lo.Find(d.Imports, func(declared ImportDeclaration) bool { return declared.Slot == slot })
}

// RequirePortable refuses a native contract in any slot or export.
func (d UnitDeclaration) RequirePortable() error {
	for _, required := range d.Imports {
		if required.Contract.Mode != PortableMode {
			return fmt.Errorf("%w: import %s of unit %s must have a portable contract, because the unit does not run in the Host", ErrContractMismatch, required.Slot, d.ID)
		}
	}
	for _, export := range d.Exports {
		if export.Contract.Mode != PortableMode {
			return fmt.Errorf("%w: export %s of unit %s must have a portable contract, because the unit does not run in the Host", ErrContractMismatch, export.Name, d.ID)
		}
	}
	return nil
}

func DeclaresPoint(exports []ExportDeclaration, contract ContractRef) bool {
	return contract.Kind == PointKind && slices.ContainsFunc(exports, func(export ExportDeclaration) bool { return export.Contract == contract })
}

func (d UnitDeclaration) equal(other UnitDeclaration) bool {
	return d.ID == other.ID && d.Profile == other.Profile && slices.EqualFunc(d.Imports, other.Imports, ImportDeclaration.equal) &&
		slices.Equal(d.Exports, other.Exports)
}

func (d UnitDeclaration) Validate() error {
	if err := d.ID.Validate(); err != nil {
		return err
	}
	if err := d.Profile.Validate(); err != nil {
		return err
	}
	exports := make(map[string]bool, len(d.Exports))
	for _, value := range d.Exports {
		if err := ValidateName("export name", value.Name); err != nil {
			return err
		}
		if exports[value.Name] {
			return fmt.Errorf("%w: unit %s declares export %s twice", ErrInvalid, d.ID, value.Name)
		}
		exports[value.Name] = true
		if err := value.Contract.Validate(); err != nil {
			return err
		}
	}
	slots := make(map[string]bool, len(d.Imports))
	for _, value := range d.Imports {
		if err := value.Validate(); err != nil {
			return err
		}
		if slots[value.Slot] {
			return fmt.Errorf("%w: unit %s declares import %s twice", ErrInvalid, d.ID, value.Slot)
		}
		slots[value.Slot] = true
	}
	return nil
}
