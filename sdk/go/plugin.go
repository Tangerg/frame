package frame

import (
	"context"
	"fmt"
	"slices"

	framevalue "github.com/Tangerg/frame/sdk/go/value"
	"github.com/samber/lo"
)

// Setup exposes only this preparation and its frozen imports. OnActivate
// registers work to run after the host has admitted the complete export set.
type Setup interface {
	Context() context.Context
	Lifetime() Lifetime
	Unit() UnitDeclaration
	Configuration() []byte
	InstanceID() string
	Import(ImportRequirement) (any, bool, error)
	Imports(slot string) ([]BoundValue, error)
	Own(Resource, ...ResourceHandle) (ResourceHandle, error)
	Cleanup(string, func() error, ...ResourceHandle) (ResourceHandle, error)
	OnActivate(func(context.Context) error) error
}

type SetupFunc func(context.Context, Setup) ([]ExportValue, error)

type ExportValue struct {
	ExportDeclaration
	Metadata any
	Value    any
}

func (e ExportValue) Validate() error {
	if err := ValidateName("export name", e.Name); err != nil {
		return err
	}
	if e.Contract.Kind != EventKind && lo.IsNil(e.Value) {
		return fmt.Errorf("%w: nil implementation for %s", ErrContractMismatch, e.Name)
	}
	return nil
}

type BoundValue struct {
	Source ExportRef
	Value  any
	// Local identifies an exact export of this same approved Unit. A driver
	// resolves it inside its own prepared execution; it is never a nil proxy.
	Local bool
}

type Unit struct {
	Declaration UnitDeclaration
	Setup       SetupFunc
}

type Definition struct {
	Revision framevalue.Digest
	Units    []Unit
}

// Plugin is a reusable declaration. Host installation operations capture it,
// so replacing the caller's handle cannot change an admitted release.
// Constructing a declaration never starts code.
type Plugin struct{ *pluginDefinition }

type pluginDefinition struct {
	revision framevalue.Digest
	units    []Unit
}

func Define(definition Definition) (*Plugin, error) {
	if err := definition.Revision.Validate(); err != nil {
		return nil, err
	}
	plugin := &Plugin{&pluginDefinition{revision: definition.Revision, units: slices.Clone(definition.Units)}}
	seen := make(map[UnitID]bool)
	for i, unit := range plugin.units {
		if err := unit.Declaration.Validate(); err != nil {
			return nil, err
		}
		if seen[unit.Declaration.ID] {
			return nil, fmt.Errorf("%w: duplicate unit", ErrInvalid)
		}
		seen[unit.Declaration.ID] = true
		if unit.Declaration.Profile == NativeGo && unit.Setup == nil {
			return nil, fmt.Errorf("%w: native unit requires setup", ErrInvalid)
		}
		if unit.Declaration.Profile != NativeGo && unit.Setup != nil {
			return nil, fmt.Errorf("%w: non-native unit cannot supply native setup", ErrInvalid)
		}
		plugin.units[i].Declaration = unit.Declaration.Clone()
	}
	return plugin, nil
}

func (p Plugin) Revision() framevalue.Digest {
	if p.pluginDefinition == nil {
		return framevalue.Digest{}
	}
	return p.revision
}

// Units returns a detached snapshot in declaration order. Mutating a returned
// declaration cannot change a subsequent installation of this release.
func (p Plugin) Units() []Unit {
	if p.pluginDefinition == nil {
		return nil
	}
	units := slices.Clone(p.units)
	for i := range units {
		units[i].Declaration = units[i].Declaration.Clone()
	}
	return units
}

func (p Plugin) MatchesDefinition(other Plugin) bool {
	if p.pluginDefinition == other.pluginDefinition {
		return true
	}
	if p.pluginDefinition == nil || other.pluginDefinition == nil {
		return false
	}
	// Only the original definition can identify a native closure. For driver
	// units, the exact release and immutable declarations identify the input.
	return p.revision == other.revision && slices.EqualFunc(p.units, other.units, func(left, right Unit) bool {
		return left.Setup == nil && right.Setup == nil && left.Declaration.equal(right.Declaration)
	})
}
