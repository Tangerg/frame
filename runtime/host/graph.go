package host

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/Tangerg/frame/sdk/go"
)

func (h *hostState) unitLocked(ref frame.UnitRef) (*frame.Unit, *installed, error) {
	installation := h.installations.records[ref.InstallationID]
	if installation == nil || !installation.record.Enabled || installation.record.Release != ref.Release {
		return nil, nil, ErrUnavailable
	}
	unit := installation.byID[ref.UnitID]
	if unit == nil {
		return nil, nil, ErrUnavailable
	}
	return unit, installation, nil
}

// UnitDriver returns the registered driver of an enabled unit at this release.
// A native Go unit has no external driver.
func (h *hostState) UnitDriver(ref frame.UnitRef) (Driver, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	unit, _, err := h.unitLocked(ref)
	if err != nil {
		return nil, err
	}
	driver := h.drivers[unit.Declaration.Profile].Driver
	if driver == nil {
		return nil, ErrUnavailable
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
	return fmt.Errorf("%w: exact export %s", frame.ErrContractMismatch, ref.Export)
}

// DeclaredExports lists the exports enabled installations declare for contract.
// It is a declaration read: no instance has necessarily published them.
func (h *hostState) DeclaredExports(contract frame.ContractRef) []frame.ExportRef {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.contracts.lookup(contract) == nil {
		return nil
	}
	return slices.Clone(h.installations.candidates(contract))
}

// BindingChoice is a consumer's explicit providers for one reachable slot left
// open by its unit. An empty provider set chooses absence.
type BindingChoice struct {
	Unit      frame.UnitRef
	Slot      string
	Providers []frame.ExportRef
}

type slotKey struct {
	unit frame.UnitRef
	slot string
}

// bindingRead records the candidates a resolution observed for an unresolved
// slot, including their absence; admission rejects the plan if they change.
type bindingRead struct {
	unit       frame.UnitRef
	slot       string
	contract   frame.ContractRef
	candidates []frame.ExportRef
}

func (h *hostState) validateBindingReadsLocked(reads []bindingRead) error {
	for _, read := range reads {
		if !slices.Equal(read.candidates, h.installations.candidates(read.contract)) {
			return fmt.Errorf("%w: providers changed for %s import %s", ErrStaleBinding, read.unit, read.slot)
		}
	}
	return nil
}

// Plan resolves declarations without starting code or granting a Use. The
// returned plan retains candidate reads, including absence, for admission.
func (h *hostState) Plan(ctx context.Context, roots ...frame.ExportRef) (BindingPlan, error) {
	return h.PlanWith(ctx, "", nil, roots...)
}

func declared(plan *declaredPlan, err error) (BindingPlan, error) {
	if err != nil {
		return BindingPlan{}, err
	}
	return BindingPlan{plan}, nil
}

// PlanWith accepts a consumer's explicit choices for slots the unit leaves open. The
// choices are an input to this capture, never another mutable routing table.
// An existing instance keeps its original setup binding or rejects the capture.
func (h *hostState) PlanWith(ctx context.Context, realm RealmID, choices []BindingChoice, roots ...frame.ExportRef) (BindingPlan, error) {
	return declared(h.plan(ctx, realm, choices, roots, nil))
}

// PlanUnit captures a unit with no required public export, such as an approved
// background entry. Unit ownership still includes its complete exact imports.
func (h *hostState) PlanUnit(ctx context.Context, realm RealmID, root frame.UnitRef, choices []BindingChoice) (BindingPlan, error) {
	return declared(h.plan(ctx, realm, choices, nil, []frame.UnitRef{root}))
}

func (h *hostState) plan(ctx context.Context, realm RealmID, choices []BindingChoice, roots []frame.ExportRef, unitRoots []frame.UnitRef) (*declaredPlan, error) {
	if err := frame.ContextError(ctx); err != nil {
		return nil, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.lifetime.IsClosing() {
		return nil, frame.ErrClosed
	}
	return h.resolveLocked(roots, unitRoots, realm, choices)
}

func (h *hostState) resolveLocked(roots []frame.ExportRef, unitRoots []frame.UnitRef, realm RealmID, choices []BindingChoice) (*declaredPlan, error) {
	chosen, err := h.indexChoicesLocked(choices)
	if err != nil {
		return nil, err
	}
	resolution := bindingResolution{
		host:                    h,
		realm:                   realm,
		remainingChoices:        chosen,
		installationGenerations: make(map[frame.InstallationID]uint64),
		visits:                  make(map[frame.UnitRef]visitState),
	}
	for _, root := range roots {
		if err := h.exportLocked(root); err != nil {
			return nil, err
		}
		if err := resolution.resolve(root.UnitRef); err != nil {
			return nil, err
		}
	}
	for _, root := range unitRoots {
		if err := resolution.resolve(root); err != nil {
			return nil, err
		}
	}
	for _, choice := range choices {
		if _, unused := resolution.remainingChoices[slotKey{unit: choice.Unit, slot: choice.Slot}]; unused {
			return nil, fmt.Errorf("%w: binding choice for %s import %s is outside the resolved graph", frame.ErrInvalid, choice.Unit, choice.Slot)
		}
	}
	binding := BindingSnapshot{Roots: slices.Clone(roots), UnitRoots: slices.Clone(unitRoots), Units: resolution.units}
	if err := binding.Validate(); err != nil {
		return nil, err
	}
	return &declaredPlan{
		planHeader:              planHeader{owner: h.domain, realm: realm, binding: binding},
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
			return nil, frame.ErrContractMismatch
		}
		if declared.Fixed != nil {
			return nil, fmt.Errorf("%w: import %s already has fixed providers", frame.ErrContractMismatch, choice.Slot)
		}
		key := slotKey{unit: choice.Unit, slot: choice.Slot}
		if _, duplicate := chosen[key]; duplicate {
			return nil, fmt.Errorf("%w: duplicate binding choice", frame.ErrInvalid)
		}
		chosen[key] = choice.Providers
	}
	return chosen, nil
}

// bindingResolution walks provider edges from the roots, binding each reached
// unit once and refusing a dependency cycle.
type bindingResolution struct {
	host                    *hostState
	realm                   RealmID
	remainingChoices        map[slotKey][]frame.ExportRef
	installationGenerations map[frame.InstallationID]uint64
	reads                   []bindingRead
	visits                  map[frame.UnitRef]visitState
	path                    []string
	units                   []UnitBinding
}

func (r *bindingResolution) resolve(ref frame.UnitRef) error {
	switch r.visits[ref] {
	case onProviderPath:
		return fmt.Errorf("%w: %s", ErrDependencyCycle, strings.Join(append(slices.Clone(r.path), ref.String()), " -> "))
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
	r.path = append(r.path, ref.String())
	defer func() { r.path = r.path[:len(r.path)-1] }()
	bound := UnitBinding{Source: ref, Configuration: installation.configuration}
	// A live instance of the same configuration keeps its original providers.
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
			return nil, fmt.Errorf("%w: existing setup binding for %s", ErrStaleBinding, original.Slot)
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
			return fmt.Errorf("unit %s requires %s: %w", ref, requirement.Slot, err)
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
		case err == frame.ErrRequiredProvider:
			err = ErrUnavailable
		case err == frame.ErrServiceCardinality && automatic:
			err = ErrAmbiguous
		}
		return nil, importFailure(ref, requirement, providers, err)
	}
	return slices.Clone(providers), nil
}

// ValidateBindingUnder checks an original durable identity against current
// installation authority. It never chooses a new provider or updates absence.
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

// validateBindingLocked checks a well-formed binding against current
// installation authority. A caller's binding is shaped by providerOrder first;
// a binding the Host derived was shaped when it was built and never changes.
func (h *hostState) validateBindingLocked(binding BindingSnapshot) error {
	if h.lifetime.IsClosing() {
		return frame.ErrClosed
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
		return ErrStaleBinding
	}
	if err := h.admission.ValidateScope(installation.scope); err != nil {
		return err
	}
	if len(declaration.Declaration.Imports) != len(unit.Imports) {
		return ErrStaleBinding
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
	if !found || declared.ImportRequirement != bound.ImportRequirement {
		return ErrStaleBinding
	}
	if declared.Fixed != nil && !slices.Equal(declared.Fixed, bound.Providers) {
		return ErrStaleBinding
	}
	for _, provider := range bound.Providers {
		if err := h.exportLocked(provider); err != nil {
			return err
		}
	}
	return nil
}
