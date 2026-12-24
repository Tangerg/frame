package host

import (
	"context"
	json "encoding/json/v2"
	"fmt"
	"slices"

	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
	"github.com/samber/lo"
)

// BindingPlan is a resolved graph that still needs admission. The units of a
// plan from Plan are not prepared yet. A plan from Activate or Capture names
// running instances.
type BindingPlan struct{ plan admissionPlan }

func (p BindingPlan) Valid() bool { return p.plan != nil }

func (p BindingPlan) Realm() RealmID {
	if p.plan == nil {
		return ""
	}
	return p.plan.header().realm
}

func (p BindingPlan) declared() (*declaredPlan, error) {
	declared, ok := p.plan.(*declaredPlan)
	if !ok {
		return nil, fmt.Errorf("%w: only a plan that Host.Plan returned can start units", frame.ErrInvalid)
	}
	return declared, nil
}

type admissionPlan interface {
	header() *planHeader
	validateLocked(*hostState) error
	acquire(context.Context, *hostState, useRequest) (Use, error)
}

type planHeader struct {
	owner   *frame.LifetimeDomain
	realm   RealmID
	binding BindingSnapshot
}

func (p *planHeader) header() *planHeader { return p }

type declaredPlan struct {
	planHeader
	reads                   []bindingRead
	installationGenerations map[frame.InstallationID]uint64
}

func (p *declaredPlan) rootUnit() (frame.UnitRef, error) {
	roots := lo.Uniq(slices.Concat(lo.Map(p.binding.Roots, func(root frame.ExportRef, _ int) frame.UnitRef { return root.UnitRef }), p.binding.UnitRoots))
	if len(roots) != 1 {
		return frame.UnitRef{}, fmt.Errorf("%w: plan names %d root units instead of one", frame.ErrInvalid, len(roots))
	}
	return roots[0], nil
}

type capturedPlan struct {
	planHeader
	reads               []bindingRead
	catalogReads        map[frame.ContractRef]uint64
	rootPublications    []string
	reconstructionError error
	index               memberIndex
	roots               map[frame.UnitRef]string
}

type memberIndex struct {
	bySource    map[exportKey]int
	bySelection map[*selectionRule]int
}

type exportKey struct {
	unit frame.UnitRef
	name string
}

func exportKeyOf(s frame.ExportRef) exportKey { return exportKey{unit: s.UnitRef, name: s.Export} }

func newCapturedPlan(header planHeader, count int) *capturedPlan {
	return &capturedPlan{
		planHeader:       header,
		rootPublications: make([]string, 0, count),
		roots:            make(map[frame.UnitRef]string),
		index:            memberIndex{bySource: make(map[exportKey]int, count)},
	}
}

func (p *capturedPlan) includeMember(member *catalogMember) error {
	unit := member.source.UnitRef
	if id, exists := p.roots[unit]; exists && id != member.instanceID {
		return fmt.Errorf("%w: the plan names two instances of unit %s", ErrAmbiguous, unit)
	}
	p.roots[unit] = member.instanceID
	p.index.bySource[exportKeyOf(member.source)] = len(p.rootPublications)
	p.rootPublications = append(p.rootPublications, member.id)
	if p.reconstructionError == nil {
		p.reconstructionError = member.reconstructionErrorIn(p.realm)
	}
	return nil
}

// RootInstance fails unless the plan names running instances and has exactly
// one root instance.
func (p BindingPlan) RootInstance() (string, error) {
	captured, ok := p.plan.(*capturedPlan)
	if ok && len(captured.roots) == 1 {
		for _, id := range captured.roots {
			return id, nil
		}
	}
	return "", fmt.Errorf("%w: the plan does not have exactly one running root unit", frame.ErrInvalid)
}

// Snapshot is plain data: it does not admit the plan. Before a business record
// stores it, check the plan with ValidatePlanUnder in the same admission.
func (p BindingPlan) Snapshot() (BindingSnapshot, error) {
	switch plan := p.plan.(type) {
	case nil:
		return BindingSnapshot{}, errNoPlan
	case *capturedPlan:
		if plan.reconstructionError != nil {
			return BindingSnapshot{}, plan.reconstructionError
		}
	}
	return p.plan.header().binding.Clone(), nil
}

type selectionRule struct {
	Contract frame.ContractRef `json:"contract"`
	Rule     string            `json:"rule"`
	Count    int               `json:"count"`
}

// Capture joins selections from one Snapshot into a plan. Their rules become
// part of the binding's identity. It fails when their units were set up with
// different bindings.
func Capture(snapshot Snapshot, selections ...SelectionRef) (BindingPlan, error) {
	if !snapshot.Valid() {
		return BindingPlan{}, errNoSnapshot
	}
	count := 0
	for _, selection := range selections {
		if selection.snapshot != snapshot.catalogSnapshot {
			return BindingPlan{}, fmt.Errorf("%w: a selection was made from another Snapshot", frame.ErrInvalid)
		}
		count += len(selection.members)
	}
	plan := newCapturedPlan(planHeader{owner: snapshot.owner, realm: snapshot.realm}, count)
	plan.catalogReads = lo.MapValues(snapshot.points, func(point contractMembers, _ frame.ContractRef) uint64 { return point.revision })
	plan.index.bySelection = make(map[*selectionRule]int, len(selections))
	graph := BindingSnapshot{Roots: make([]frame.ExportRef, 0, count)}
	units := make(map[frame.UnitRef]UnitBinding)
	rules := make([]*selectionRule, 0, len(selections))
	for _, selection := range selections {
		rules = append(rules, selection.rule)
		plan.index.bySelection[selection.rule] = len(plan.rootPublications)
		for _, member := range selection.members {
			if err := plan.includeMember(member); err != nil {
				return BindingPlan{}, err
			}
			graph.Roots = append(graph.Roots, member.source)
			for _, unit := range member.units {
				previous, exists := units[unit.Source]
				if !exists {
					units[unit.Source] = unit
					graph.Units = append(graph.Units, unit)
				} else if !previous.equal(unit) {
					return BindingPlan{}, fmt.Errorf("%w: two selected members use unit %s with different providers or configurations", frame.ErrInvalid, unit.Source)
				}
			}
		}
	}
	if len(rules) > 0 {
		encoded, err := json.Marshal(rules, json.Deterministic(true))
		if err != nil {
			return BindingPlan{}, err
		}
		graph.Selection = framevalue.Hash(encoded)
	}
	plan.binding = graph
	return BindingPlan{plan}, nil
}

func (h *hostState) ValidatePlanUnder(ctx context.Context, plan BindingPlan) (BindingSnapshot, error) {
	if err := h.admission.CheckAdmitted(ctx); err != nil {
		return BindingSnapshot{}, err
	}
	h.mu.Lock()
	err := h.validatePlanLocked(plan.plan)
	h.mu.Unlock()
	if err != nil {
		return BindingSnapshot{}, err
	}
	return plan.Snapshot()
}

func (h *hostState) validatePlanLocked(plan admissionPlan) error {
	if plan == nil || plan.header().owner != h.domain {
		return fmt.Errorf("%w: the plan belongs to another Host", ErrStaleBinding)
	}
	if h.lifetime.IsClosing() {
		return errHostClosed
	}
	return plan.validateLocked(h)
}

func (p *declaredPlan) validateLocked(h *hostState) error {
	for _, bound := range p.binding.Units {
		unit, installation, err := h.unitLocked(bound.Source)
		if err != nil {
			return err
		}
		if p.installationGenerations[bound.Source.InstallationID] != installation.scope.Generation() {
			return fmt.Errorf("%w: installation %s has changed", ErrStaleBinding, bound.Source.InstallationID)
		}
		realm, err := h.realmLocked(unit.Declaration, p.realm)
		if err != nil {
			return err
		}
		actual := h.resident.current(bound.Source, realm)
		if actual != nil && !actual.binding.equal(bound) {
			return fmt.Errorf("%w: unit %s now runs with other providers or another configuration", ErrStaleBinding, bound.Source)
		}
		if prepared := actual != nil && !actual.preparation.pending(); prepared {
			continue
		}
		for _, requirement := range bound.Imports {
			for _, provider := range requirement.Providers {
				if err := h.validateProviderLocked(provider, p.realm); err != nil {
					return err
				}
			}
		}
	}
	for _, source := range p.binding.Roots {
		if err := h.validateProviderLocked(source, p.realm); err != nil {
			return err
		}
	}
	return h.validateBindingReadsLocked(p.reads)
}

func (p *capturedPlan) validateLocked(h *hostState) error {
	if err := h.validateBindingReadsLocked(p.reads); err != nil {
		return err
	}
	for ref, revision := range p.catalogReads {
		if h.catalog.contracts[ref].revision != revision {
			return fmt.Errorf("%w: the point %s has changed", ErrStaleBinding, ref)
		}
	}
	for _, id := range p.rootPublications {
		if h.catalog.live[id] == nil {
			return fmt.Errorf("%w: an export of the plan is not published any more", ErrStaleBinding)
		}
	}
	for source, id := range p.roots {
		instance := h.resident.byID[id]
		if instance == nil {
			return fmt.Errorf("%w: the unit %s has ended", ErrStaleBinding, source)
		}
		if err := instance.validateServingLocked(); err != nil {
			return err
		}
	}
	return nil
}

func (p *declaredPlan) acquire(ctx context.Context, h *hostState, config useRequest) (Use, error) {
	return h.acquireActivated(ctx, config, "", h.plannedBinding(p))
}

func (p *capturedPlan) acquire(ctx context.Context, h *hostState, config useRequest) (Use, error) {
	return h.acquirePrepared(ctx, p, config, "")
}

func (h *hostState) validateProviderLocked(source frame.ExportRef, realm RealmID) error {
	unit, _, err := h.unitLocked(source.UnitRef)
	if err != nil {
		return err
	}
	realm, err = h.realmLocked(unit.Declaration, realm)
	if err != nil {
		return err
	}
	instance := h.resident.current(source.UnitRef, realm)
	if instance == nil || instance.preparation.pending() {
		return nil
	}
	_, err = h.catalog.bound(instance, source)
	return err
}
