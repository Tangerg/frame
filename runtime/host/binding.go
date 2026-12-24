package host

import (
	"cmp"
	"fmt"
	"slices"

	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
	"github.com/samber/lo"
)

// ImportBinding is a declared slot and the providers that a binding resolved
// for it. Without Providers it was resolved to nothing.
type ImportBinding struct {
	frame.ImportRequirement
	Providers []frame.ExportRef `json:"providers"`
}

func (b ImportBinding) Clone() ImportBinding {
	b.Providers = slices.Clone(b.Providers)
	return b
}

func (b ImportBinding) equal(other ImportBinding) bool {
	return b.ImportRequirement == other.ImportRequirement && slices.Equal(b.Providers, other.Providers)
}

func (b ImportBinding) Validate() error {
	if err := b.ImportRequirement.Validate(); err != nil {
		return err
	}
	return b.ValidateProviders(b.Providers)
}

type UnitBinding struct {
	Source        frame.UnitRef     `json:"source"`
	Configuration framevalue.Digest `json:"configuration"`
	Imports       []ImportBinding   `json:"imports"`
}

func (b UnitBinding) Clone() UnitBinding {
	b.Imports = slices.Clone(b.Imports)
	for i := range b.Imports {
		b.Imports[i] = b.Imports[i].Clone()
	}
	return b
}

func (b UnitBinding) canonical() UnitBinding {
	b.Imports = slices.SortedFunc(slices.Values(b.Imports), func(a, b ImportBinding) int { return cmp.Compare(a.Slot, b.Slot) })
	return b
}

func (b UnitBinding) equal(other UnitBinding) bool {
	if b.Source != other.Source || b.Configuration != other.Configuration || len(b.Imports) != len(other.Imports) {
		return false
	}
	for _, left := range b.Imports {
		index := slices.IndexFunc(other.Imports, func(right ImportBinding) bool { return right.Slot == left.Slot })
		if index < 0 || !left.equal(other.Imports[index]) {
			return false
		}
	}
	return true
}

// BindingSnapshot is plain data: it grants nothing and keeps nothing running.
// Selection is empty in the binding of a Setup.
type BindingSnapshot struct {
	Roots     []frame.ExportRef `json:"roots"`
	UnitRoots []frame.UnitRef   `json:"unitRoots"`
	Units     []UnitBinding     `json:"units"`
	Selection framevalue.Digest `json:"selection,omitzero"`
}

// ParseBinding checks only the shape. ValidateBindingUnder checks a stored
// binding against the current installations.
func ParseBinding(data []byte) (BindingSnapshot, error) {
	var binding BindingSnapshot
	if err := framevalue.DecodeValue(data, &binding, "binding"); err != nil {
		return BindingSnapshot{}, err
	}
	if err := binding.Validate(); err != nil {
		return BindingSnapshot{}, err
	}
	return binding, nil
}

func (b BindingSnapshot) Clone() BindingSnapshot {
	b.Roots = slices.Clone(b.Roots)
	b.UnitRoots = slices.Clone(b.UnitRoots)
	b.Units = slices.Clone(b.Units)
	for i := range b.Units {
		b.Units[i] = b.Units[i].Clone()
	}
	return b
}

func (b BindingSnapshot) sameIdentity(other BindingSnapshot) bool {
	if b.Selection != other.Selection || len(b.Units) != len(other.Units) ||
		!slices.Equal(b.Roots, other.Roots) || !slices.Equal(b.UnitRoots, other.UnitRoots) {
		return false
	}
	units := make(map[frame.UnitRef]UnitBinding, len(other.Units))
	for _, unit := range other.Units {
		units[unit.Source] = unit
	}
	return !slices.ContainsFunc(b.Units, func(unit UnitBinding) bool {
		matched, found := units[unit.Source]
		return !found || !unit.equal(matched)
	})
}

func (b BindingSnapshot) Validate() error {
	_, err := b.providerOrder()
	return err
}

func (b BindingSnapshot) providerOrder() ([]UnitBinding, error) {
	units := make(map[frame.UnitRef]UnitBinding, len(b.Units))
	for _, unit := range b.Units {
		if _, found := units[unit.Source]; found {
			return nil, fmt.Errorf("%w: the binding lists unit %s twice", frame.ErrInvalid, unit.Source)
		}
		units[unit.Source] = unit
	}
	if err := b.validateRoots(units); err != nil {
		return nil, err
	}
	walk := providerWalk{
		units: units, visits: make(map[frame.UnitRef]visitState, len(units)),
		installations: make(map[frame.InstallationID]UnitBinding),
	}
	for _, root := range b.Roots {
		if err := walk.visit(root.UnitRef); err != nil {
			return nil, err
		}
	}
	for _, root := range b.UnitRoots {
		if err := walk.visit(root); err != nil {
			return nil, err
		}
	}
	if len(walk.ordered) != len(b.Units) {
		return nil, fmt.Errorf("%w: the binding lists units that its roots do not need", frame.ErrInvalid)
	}
	return walk.ordered, nil
}

func (b UnitBinding) validate() error {
	if err := b.Source.Validate(); err != nil {
		return err
	}
	if err := b.Configuration.Validate(); err != nil {
		return err
	}
	slots := make(map[string]bool)
	for _, binding := range b.Imports {
		if slots[binding.Slot] {
			return fmt.Errorf("%w: the binding of unit %s lists import %s twice", frame.ErrInvalid, b.Source, binding.Slot)
		}
		slots[binding.Slot] = true
		if err := binding.Validate(); err != nil {
			return err
		}
	}
	return nil
}

func (b BindingSnapshot) validateRoots(units map[frame.UnitRef]UnitBinding) error {
	for _, root := range b.Roots {
		if err := root.Validate(); err != nil {
			return err
		}
		if _, exists := units[root.UnitRef]; !exists {
			return fmt.Errorf("%w: the binding does not list its root unit %s", frame.ErrInvalid, root.UnitRef)
		}
	}
	unitRoots := make(map[frame.UnitRef]bool, len(b.UnitRoots))
	for _, root := range b.UnitRoots {
		if err := root.Validate(); err != nil {
			return err
		}
		if _, exists := units[root]; !exists {
			return fmt.Errorf("%w: the binding does not list its root unit %s", frame.ErrInvalid, root)
		}
		if unitRoots[root] {
			return fmt.Errorf("%w: the binding names the root unit %s twice", frame.ErrInvalid, root)
		}
		unitRoots[root] = true
	}
	return nil
}

type visitState uint8

const (
	onProviderPath visitState = iota + 1
	providersVisited
)

type providerWalk struct {
	units         map[frame.UnitRef]UnitBinding
	visits        map[frame.UnitRef]visitState
	installations map[frame.InstallationID]UnitBinding
	ordered       []UnitBinding
}

func (w *providerWalk) visit(ref frame.UnitRef) error {
	switch w.visits[ref] {
	case onProviderPath:
		return fmt.Errorf("%w: %s", ErrDependencyCycle, ref)
	case providersVisited:
		return nil
	}
	unit, found := w.units[ref]
	if !found {
		return fmt.Errorf("%w: the binding does not list the provider %s", frame.ErrInvalid, ref)
	}
	if err := unit.validate(); err != nil {
		return err
	}
	if original, found := w.installations[ref.InstallationID]; found && (original.Source.Release != ref.Release || original.Configuration != unit.Configuration) {
		return fmt.Errorf("%w: the binding uses two releases or configurations of installation %s", frame.ErrInvalid, ref.InstallationID)
	}
	w.installations[ref.InstallationID] = unit
	w.visits[ref] = onProviderPath
	for _, imp := range unit.Imports {
		for _, provider := range imp.Providers {
			if provider.UnitRef == ref {
				continue
			}
			if err := w.visit(provider.UnitRef); err != nil {
				return err
			}
		}
	}
	w.visits[ref] = providersVisited
	w.ordered = append(w.ordered, unit)
	return nil
}

func (b BindingSnapshot) Dependencies() []frame.ReleaseRef {
	return frame.CompactReleases(lo.Map(b.Units, func(unit UnitBinding, _ int) frame.ReleaseRef { return unit.Source.ReleaseRef }))
}

// Canonical is the document that Identity hashes. It sorts units and slots but
// keeps the order of roots and providers, which is part of the identity.
func (b BindingSnapshot) Canonical() (framevalue.JSON, error) {
	if err := b.Validate(); err != nil {
		return framevalue.JSON{}, err
	}
	value := b
	value.Units = lo.Map(b.Units, func(unit UnitBinding, _ int) UnitBinding { return unit.canonical() })
	slices.SortFunc(value.Units, func(a, b UnitBinding) int { return a.Source.Compare(b.Source) })
	return framevalue.EncodeJSON(value)
}

func (b BindingSnapshot) Identity() (framevalue.Digest, error) {
	canonical, err := b.Canonical()
	return canonical.Digest(), err
}
