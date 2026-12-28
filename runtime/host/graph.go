package host

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/Tangerg/frame/sdk/go"
	"github.com/samber/lo"
)

func (h *hostState) unitLocked(ref frame.UnitRef) (*frame.Unit, *installed, error) {
	installation := h.installations.records[ref.InstallationID]
	if installation == nil || !installation.record.Enabled || installation.record.Release != ref.Release {
		return nil, nil, fmt.Errorf("%w: installation %s is not enabled with release %s", ErrUnavailable, ref.InstallationID, ref.Release)
	}
	unit := installation.byID[ref.UnitID]
	if unit == nil {
		return nil, nil, fmt.Errorf("%w: installation %s has no unit %s", ErrUnavailable, ref.InstallationID, ref.UnitID)
	}
	return unit, installation, nil
}

// UnitDriver returns ErrUnavailable for a native Go unit, which has no driver.
func (h *hostState) UnitDriver(ref frame.UnitRef) (Driver, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	unit, _, err := h.unitLocked(ref)
	if err != nil {
		return nil, err
	}
	driver := h.drivers[unit.Declaration.Profile].Driver
	if driver == nil {
		return nil, fmt.Errorf("%w: unit %s runs without a driver", ErrUnavailable, ref)
	}
	return driver, nil
}

func (h *hostState) exportLocked(ref frame.ExportRef) error {
	if err := ref.Validate(); err != nil {
		return err
	}
	unit, _, err := h.unitLocked(ref.UnitRef)
	if err != nil {
		return err
	}
	for _, export := range unit.Declaration.Exports {
		if export.Name == ref.Export && export.Contract == ref.Contract {
			return nil
		}
	}
	return fmt.Errorf("%w: unit %s declares no export %s with contract %s", frame.ErrContractMismatch, ref.UnitRef, ref.Export, ref.Contract)
}

// DeclaredExports lists what enabled installations declare for contract. Their
// instances may not have published it.
func (h *hostState) DeclaredExports(contract frame.ContractRef) []frame.ExportRef {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.contracts.lookup(contract) == nil {
		return nil
	}
	return slices.Clone(h.installations.candidates(contract))
}

// BindingChoice selects the providers of one slot. Without Providers the slot
// stays empty.
type BindingChoice struct {
	Unit      frame.UnitRef
	Slot      string
	Providers []frame.ExportRef
}

type slotKey struct {
	unit frame.UnitRef
	slot string
}

type bindingRead struct {
	unit       frame.UnitRef
	slot       string
	contract   frame.ContractRef
	candidates []frame.ExportRef
}

func (h *hostState) validateBindingReadsLocked(reads []bindingRead) error {
	for _, read := range reads {
		if !slices.Equal(read.candidates, h.installations.candidates(read.contract)) {
			return fmt.Errorf("%w: the possible providers for import %s of unit %s have changed", ErrStaleBinding, read.slot, read.unit)
		}
	}
	return nil
}

type PlanRequest struct {
	// Realm is where a RealmDriver runs its units.
	Realm RealmID
	// Roots are the exports that a Use of the plan can borrow.
	Roots []frame.ExportRef
	// UnitRoots are units that need no public export, such as a background
	// entry.
	UnitRoots []frame.UnitRef
	Choices   []BindingChoice
}

// Plan resolves providers without starting code or granting a Use. A later
// admission refuses the plan when its candidates have changed. A running
// instance keeps its binding: Plan fails when the request needs another one.
func (h *hostState) Plan(ctx context.Context, request PlanRequest) (BindingPlan, error) {
	if err := frame.ContextError(ctx); err != nil {
		return BindingPlan{}, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.lifetime.IsClosing() {
		return BindingPlan{}, errHostClosed
	}
	plan, err := h.resolveLocked(request)
	if err != nil {
		return BindingPlan{}, err
	}
	return BindingPlan{plan}, nil
}

func (h *hostState) resolveLocked(request PlanRequest) (*declaredPlan, error) {
	chosen, err := h.indexChoicesLocked(request.Choices)
	if err != nil {
		return nil, err
	}
	resolution := bindingResolution{
		host:                    h,
		realm:                   request.Realm,
		remainingChoices:        chosen,
		installationGenerations: make(map[frame.InstallationID]uint64),
		visits:                  make(map[frame.UnitRef]visitState),
	}
	for _, root := range request.Roots {
		if err := h.exportLocked(root); err != nil {
			return nil, err
		}
		if err := resolution.resolve(root.UnitRef); err != nil {
			return nil, err
		}
	}
	for _, root := range request.UnitRoots {
		if err := resolution.resolve(root); err != nil {
			return nil, err
		}
	}
	for _, choice := range request.Choices {
		if _, unused := resolution.remainingChoices[slotKey{unit: choice.Unit, slot: choice.Slot}]; unused {
			return nil, fmt.Errorf("%w: the plan does not need the choice for import %s of unit %s", frame.ErrInvalid, choice.Slot, choice.Unit)
		}
	}
	binding := BindingSnapshot{Roots: slices.Clone(request.Roots), UnitRoots: slices.Clone(request.UnitRoots), Units: resolution.units}
	return &declaredPlan{
		planHeader:              planHeader{owner: h.domain, realm: request.Realm, binding: binding},
		reads:                   resolution.reads,
		installationGenerations: resolution.installationGenerations,
	}, nil
}

func (h *hostState) indexChoicesLocked(choices []BindingChoice) (map[slotKey][]frame.ExportRef, error) {
	chosen := make(map[slotKey][]frame.ExportRef, len(choices))
	for _, choice := range choices {
		unit, _, err := h.unitLocked(choice.Unit)
		if err != nil {
			return nil, err
		}
		declared, found := unit.Declaration.ImportSlot(choice.Slot)
		if !found {
			return nil, fmt.Errorf("%w: unit %s declares no import %s", frame.ErrContractMismatch, choice.Unit, choice.Slot)
		}
		if declared.Fixed != nil {
			return nil, fmt.Errorf("%w: the declaration of unit %s fixes the providers for import %s", frame.ErrContractMismatch, choice.Unit, choice.Slot)
		}
		key := slotKey{unit: choice.Unit, slot: choice.Slot}
		if _, duplicate := chosen[key]; duplicate {
			return nil, fmt.Errorf("%w: two choices for import %s of unit %s", frame.ErrInvalid, choice.Slot, choice.Unit)
		}
		chosen[key] = choice.Providers
	}
	return chosen, nil
}

type bindingResolution struct {
	host                    *hostState
	realm                   RealmID
	remainingChoices        map[slotKey][]frame.ExportRef
	installationGenerations map[frame.InstallationID]uint64
	reads                   []bindingRead
	visits                  map[frame.UnitRef]visitState
	path                    []frame.UnitRef
	units                   []UnitBinding
}

func (r *bindingResolution) resolve(ref frame.UnitRef) error {
	switch r.visits[ref] {
	case onProviderPath:
		return fmt.Errorf("%w: %s", ErrDependencyCycle, strings.Join(lo.Map(append(r.path, ref), func(unit frame.UnitRef, _ int) string { return unit.String() }), " -> "))
	case providersVisited:
		return nil
	}
	h := r.host
	unit, installation, err := h.unitLocked(ref)
	if err != nil {
		return err
	}
	realm, err := h.realmLocked(unit.Declaration, r.realm)
	if err != nil {
		return err
	}
	r.visits[ref] = onProviderPath
	r.path = append(r.path, ref)
	defer func() { r.path = r.path[:len(r.path)-1] }()
	bound := UnitBinding{Source: ref, Configuration: installation.configuration}
	if existing := h.resident.current(ref, realm); existing != nil && existing.binding.Configuration == bound.Configuration {
		r.reads = append(r.reads, existing.preparation.reads...)
		bound.Imports, err = r.retained(ref, existing.binding.Imports)
	} else {
		bound.Imports, err = r.resolved(ref, unit.Declaration)
	}
	if err != nil {
		return err
	}
	r.visits[ref] = providersVisited
	r.installationGenerations[ref.InstallationID] = installation.scope.Generation()
	r.units = append(r.units, bound)
	return nil
}

func (r *bindingResolution) retained(ref frame.UnitRef, imports []ImportBinding) ([]ImportBinding, error) {
	bound := make([]ImportBinding, 0, len(imports))
	for _, original := range imports {
		if chosen, exists := r.takeChoice(ref, original.Slot); exists && !slices.Equal(chosen, original.Providers) {
			return nil, fmt.Errorf("%w: unit %s already runs with other providers for import %s", ErrStaleBinding, ref, original.Slot)
		}
		if err := r.resolveProviders(ref, original.ImportRequirement, original.Providers); err != nil {
			return nil, err
		}
		bound = append(bound, original.Clone())
	}
	return bound, nil
}

func (r *bindingResolution) resolved(ref frame.UnitRef, unit frame.UnitDeclaration) ([]ImportBinding, error) {
	bound := make([]ImportBinding, 0, len(unit.Imports))
	for _, declared := range unit.Imports {
		requirement := declared.ImportRequirement
		providers, err := r.providers(ref, requirement, declared.Fixed)
		if err != nil {
			return nil, err
		}
		if err := r.resolveProviders(ref, requirement, providers); err != nil {
			return nil, err
		}
		bound = append(bound, ImportBinding{ImportRequirement: requirement, Providers: providers})
	}
	return bound, nil
}

func (r *bindingResolution) resolveProviders(ref frame.UnitRef, requirement frame.ImportRequirement, providers []frame.ExportRef) error {
	for _, provider := range providers {
		if err := r.host.exportLocked(provider); err != nil {
			return importFailure(ref, requirement, providers, err)
		}
		if provider.UnitRef == ref {
			continue
		}
		if err := r.resolve(provider.UnitRef); err != nil {
			return fmt.Errorf("unit %s needs import %s: %w", ref, requirement.Slot, err)
		}
	}
	return nil
}

func (r *bindingResolution) takeChoice(ref frame.UnitRef, slot string) ([]frame.ExportRef, bool) {
	key := slotKey{unit: ref, slot: slot}
	providers, chosen := r.remainingChoices[key]
	delete(r.remainingChoices, key)
	return providers, chosen
}

func (r *bindingResolution) providers(ref frame.UnitRef, requirement frame.ImportRequirement, providers []frame.ExportRef) ([]frame.ExportRef, error) {
	explicit, chosen := r.takeChoice(ref, requirement.Slot)
	automatic := providers == nil && !chosen
	switch {
	case chosen:
		providers = explicit
	case automatic:
		providers = r.host.installations.candidates(requirement.Contract)
		r.reads = append(r.reads, bindingRead{unit: ref, slot: requirement.Slot, contract: requirement.Contract, candidates: providers})
	}
	if err := requirement.ValidateProviders(providers); err != nil {
		switch {
		case errors.Is(err, frame.ErrRequiredProvider):
			err = fmt.Errorf("%w: no provider", ErrUnavailable)
		case automatic && errors.Is(err, frame.ErrServiceCardinality):
			err = ErrAmbiguous
		}
		return nil, importFailure(ref, requirement, providers, err)
	}
	return slices.Clone(providers), nil
}

// ValidateBindingUnder checks a stored binding against the current
// installations and never picks another provider. Call it inside Admit.
func (h *hostState) ValidateBindingUnder(ctx context.Context, binding BindingSnapshot) error {
	_, err := h.bindingOrderUnder(ctx, binding)
	return err
}

func (h *hostState) bindingOrderUnder(ctx context.Context, binding BindingSnapshot) ([]UnitBinding, error) {
	if err := h.admission.CheckAdmitted(ctx); err != nil {
		return nil, err
	}
	ordered, err := binding.providerOrder()
	if err != nil {
		return nil, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return ordered, h.validateBindingLocked(binding)
}

func (h *hostState) validateBindingLocked(binding BindingSnapshot) error {
	if h.lifetime.IsClosing() {
		return errHostClosed
	}
	for _, unit := range binding.Units {
		if err := h.validateUnitBindingLocked(unit); err != nil {
			return err
		}
	}
	for _, root := range binding.Roots {
		if err := h.exportLocked(root); err != nil {
			return err
		}
	}
	return nil
}

func (h *hostState) validateUnitBindingLocked(unit UnitBinding) error {
	declaration, installation, err := h.unitLocked(unit.Source)
	if err != nil {
		return err
	}
	if installation.configuration != unit.Configuration {
		return fmt.Errorf("%w: the configuration of the installation %s has changed", ErrStaleBinding, unit.Source.InstallationID)
	}
	if len(declaration.Declaration.Imports) != len(unit.Imports) {
		return fmt.Errorf("%w: the binding of the unit %s has %d imports, and the unit declares %d", ErrStaleBinding, unit.Source, len(unit.Imports), len(declaration.Declaration.Imports))
	}
	for _, bound := range unit.Imports {
		if err := h.validateImportBindingLocked(declaration.Declaration, bound); err != nil {
			return err
		}
	}
	return nil
}

func (h *hostState) validateImportBindingLocked(declaration frame.UnitDeclaration, bound ImportBinding) error {
	declared, found := declaration.ImportSlot(bound.Slot)
	if !found || declared.ImportRequirement != bound.ImportRequirement || declared.Fixed != nil && !slices.Equal(declared.Fixed, bound.Providers) {
		return fmt.Errorf("%w: the unit %s does not declare the import %s as the binding has it", ErrStaleBinding, declaration.ID, bound.Slot)
	}
	for _, provider := range bound.Providers {
		if err := h.exportLocked(provider); err != nil {
			return err
		}
	}
	return nil
}
