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

// BindingPlan is an exact graph awaiting admission. A declared plan still
// needs preparation and retains the installation generations and candidate
// reads it depends on. A captured plan names the exact catalog members and
// instances it borrows.
type BindingPlan struct{ plan admissionPlan }

// Valid reports whether the handle names a planned graph; the zero BindingPlan does not.
func (p BindingPlan) Valid() bool { return p.plan != nil }

// Realm names the execution realm the plan was resolved for, or none.
func (p BindingPlan) Realm() RealmID {
	if p.plan == nil {
		return ""
	}
	return p.plan.header().realm
}

// declared returns a plan that still needs preparation. A captured plan already
// names its executions.
func (p BindingPlan) declared() (*declaredPlan, error) {
	declared, ok := p.plan.(*declaredPlan)
	if !ok {
		return nil, frame.ErrInvalid
	}
	return declared, nil
}

// admissionPlan is closed over *declaredPlan and *capturedPlan. Each variant
// owns the checks and the acquisition path its own evidence requires.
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

// rootUnit is the one unit that every root of the plan names.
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
	publicationIDs      []string // Same order as binding.Roots.
	reconstructionError error
	index               memberIndex
	// An export address has no Realm component. All roots of the same
	// unit must refer to a single execution, even across separate selections.
	roots map[frame.UnitRef]string
}

// Indexes belong to the immutable plan. A Use holds only the publications
// in that order, so it can release their payloads independently of the plan.
type memberIndex struct {
	bySource    map[exportKey]int
	bySelection map[*selectionRule]int
}

// A unit publishes each export name once. Its contract still has to
// match when an external reference is used to borrow the publication.
type exportKey struct {
	unit frame.UnitRef
	name string
}

func exportKeyOf(s frame.ExportRef) exportKey { return exportKey{unit: s.UnitRef, name: s.Export} }

func newCapturedPlan(header planHeader, count int) *capturedPlan {
	return &capturedPlan{
		planHeader:     header,
		publicationIDs: make([]string, 0, count),
		roots:          make(map[frame.UnitRef]string),
		index:          memberIndex{bySource: make(map[exportKey]int, count)},
	}
}

func (p *capturedPlan) includeMember(member *catalogMember) error {
	unit := member.source.UnitRef
	if id, exists := p.roots[unit]; exists && id != member.instanceID {
		return fmt.Errorf("%w: multiple executions of %s", ErrAmbiguous, unit)
	}
	p.roots[unit] = member.instanceID
	p.index.bySource[exportKeyOf(member.source)] = len(p.publicationIDs)
	p.publicationIDs = append(p.publicationIDs, member.id)
	if p.reconstructionError == nil {
		p.reconstructionError = member.reconstructionErrorIn(p.realm)
	}
	return nil
}

// RootInstance identifies the original execution when a prepared plan has one root instance.
func (p BindingPlan) RootInstance() (string, error) {
	captured, ok := p.plan.(*capturedPlan)
	if ok && len(captured.roots) == 1 {
		for _, id := range captured.roots {
			return id, nil
		}
	}
	return "", frame.ErrInvalid
}

// Snapshot is an immutable data projection, not admission or a commit receipt.
// A new business record validates its original plan with ValidatePlanUnder in
// that record's shared admission before retaining this exact graph.
func (p BindingPlan) Snapshot() (BindingSnapshot, error) {
	switch plan := p.plan.(type) {
	case nil:
		return BindingSnapshot{}, frame.ErrInvalid
	case *capturedPlan:
		if plan.reconstructionError != nil {
			return BindingSnapshot{}, plan.reconstructionError
		}
	}
	return p.plan.header().binding.Clone(), nil
}

// The address identifies one selection in memory. The encoded fields
// preserve which ordered roots belong to each rule, including empty ones.
type selectionRule struct {
	Contract frame.ContractRef `json:"contract"`
	Rule     string            `json:"rule"`
	Count    int               `json:"count"`
}

// Capture freezes selections into one exact graph. The selection rules become
// part of the binding identity; the members' setup bindings must agree.
func Capture(snapshot Snapshot, selections ...SelectionRef) (BindingPlan, error) {
	if !snapshot.Valid() {
		return BindingPlan{}, frame.ErrInvalid
	}
	count := 0
	for _, selection := range selections {
		if selection.snapshot != snapshot.catalogSnapshot {
			return BindingPlan{}, frame.ErrInvalid
		}
		count += len(selection.members)
	}
	plan := newCapturedPlan(planHeader{owner: snapshot.owner, realm: snapshot.realm}, count)
	plan.catalogReads = lo.MapValues(snapshot.points, func(point contractMembers, _ frame.ContractRef) uint64 { return point.revision })
	plan.index.bySelection = make(map[*selectionRule]int, len(selections))
	graph := BindingSnapshot{Roots: make([]frame.ExportRef, 0, count)}
	// Every member's units are already a provider-first closure. Appending the
	// ones not yet captured keeps that order for the combined graph.
	units := make(map[frame.UnitRef]UnitBinding)
	rules := make([]*selectionRule, 0, len(selections))
	for _, selection := range selections {
		rules = append(rules, selection.rule)
		plan.index.bySelection[selection.rule] = len(plan.publicationIDs)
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
					return BindingPlan{}, fmt.Errorf("%w: incompatible setup bindings", frame.ErrInvalid)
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
		return ErrStaleBinding
	}
	if h.lifetime.IsClosing() {
		return frame.ErrClosed
	}
	return plan.validateLocked(h)
}

// An enabled installation keeps its scope generation only while its release and
// configuration are unchanged. The planned generation therefore vouches for
// every declaration this graph was resolved from, and only live instances and
// the candidate reads can still have moved.
func (p *declaredPlan) validateLocked(h *hostState) error {
	for _, bound := range p.binding.Units {
		unit, installation, err := h.unitLocked(bound.Source)
		if err != nil {
			return err
		}
		if p.installationGenerations[bound.Source.InstallationID] != installation.scope.Generation() {
			return fmt.Errorf("%w: installation generation changed for %s", ErrStaleBinding, bound.Source.InstallationID)
		}
		realm, err := h.realmLocked(unit.Declaration, p.realm)
		if err != nil {
			return err
		}
		actual := h.resident.current(bound.Source, realm)
		if actual != nil && !actual.binding.equal(bound) {
			return fmt.Errorf("%w: unit acquired another setup binding", ErrStaleBinding)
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

// A captured plan stays admissible only while every catalog read, member and
// instance it names is unchanged and still serving.
func (p *capturedPlan) validateLocked(h *hostState) error {
	if err := h.validateBindingReadsLocked(p.reads); err != nil {
		return err
	}
	for ref, revision := range p.catalogReads {
		if h.catalog.contracts[ref].revision != revision {
			return ErrStaleBinding
		}
	}
	for _, id := range p.publicationIDs {
		if h.catalog.live[id] == nil {
			return ErrStaleBinding
		}
	}
	for _, id := range p.roots {
		instance := h.resident.byID[id]
		if instance == nil {
			return ErrStaleBinding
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

// validateProviderLocked accepts an export whose instance has not prepared yet;
// a prepared instance must still serve the original setup export.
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
