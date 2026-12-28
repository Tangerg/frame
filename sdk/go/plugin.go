package frame

import (
	"context"
	"fmt"
	"slices"

	framevalue "github.com/Tangerg/frame/sdk/go/value"
	"github.com/samber/lo"
)

// Setup gives one preparation its frozen imports. OnActivate registers work
// that runs after the Host has admitted the complete export set.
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
		return fmt.Errorf("%w: the value of export %s is nil", ErrContractMismatch, e.Name)
	}
	return nil
}

type BoundValue struct {
	Source ExportRef
	Value  any
	// Local marks an export of the same Unit. Value is nil: the driver
	// resolves it inside the execution it prepares.
	Local bool
}

// Unit is a part of a plugin that starts on its own. Only a unit that runs in
// the Host has a Setup.
type Unit struct {
	Declaration UnitDeclaration
	Setup       SetupFunc
}

// Definition describes a plugin to Define. Revision identifies the release
// that the units come from.
type Definition struct {
	Revision framevalue.Digest
	Units    []Unit
}

// Plugin is a checked Definition that a Host can install. Copies share it, and
// so can several installations.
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
			return nil, fmt.Errorf("%w: the plugin has two units with the ID %s", ErrInvalid, unit.Declaration.ID)
		}
		seen[unit.Declaration.ID] = true
		if unit.Declaration.Profile == NativeGo && unit.Setup == nil {
			return nil, fmt.Errorf("%w: unit %s runs in the Host, so it needs a Setup function", ErrInvalid, unit.Declaration.ID)
		}
		if unit.Declaration.Profile != NativeGo && unit.Setup != nil {
			return nil, fmt.Errorf("%w: unit %s cannot have a Setup function, because the driver of the profile %s prepares it", ErrInvalid, unit.Declaration.ID, unit.Declaration.Profile)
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

// Units returns a copy in declaration order.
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
	return p.revision == other.revision && slices.EqualFunc(p.units, other.units, func(left, right Unit) bool {
		return left.Setup == nil && right.Setup == nil && left.Declaration.equal(right.Declaration)
	})
}
