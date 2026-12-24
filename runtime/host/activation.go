package host

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"maps"

	"github.com/Tangerg/frame/sdk/go"
)

type activationBinding func(admitted context.Context) (BindingSnapshot, []bindingRead, error)

// Activate prepares the units of plan. The returned plan names the instances
// that it prepared, and Acquire refuses it once one of them is withdrawn.
// Canceling ctx ends only the wait: the preparation continues.
func (h *hostState) Activate(ctx context.Context, plan BindingPlan) (BindingPlan, error) {
	declared, err := plan.declared()
	if err != nil {
		return BindingPlan{}, err
	}
	var preparation *bindingPreparation
	err = h.admission.Admit(ctx, func(admitted context.Context) error {
		var err error
		preparation, err = h.planPreparation(admitted, declared.realm, preparationScope{}, h.plannedBinding(declared))
		return err
	})
	if err != nil {
		return BindingPlan{}, err
	}
	prepared, err := preparation.prepare(ctx)
	if err != nil {
		return BindingPlan{}, err
	}
	return BindingPlan{prepared}, nil
}

func (h *hostState) plannedBinding(plan *declaredPlan) activationBinding {
	return func(context.Context) (BindingSnapshot, []bindingRead, error) {
		h.mu.Lock()
		defer h.mu.Unlock()
		if err := h.validatePlanLocked(plan); err != nil {
			return BindingSnapshot{}, nil, err
		}
		return plan.binding, plan.reads, nil
	}
}

func (h *hostState) acceptedBinding(recordID string, grant ScopeGrant) activationBinding {
	return func(admitted context.Context) (BindingSnapshot, []bindingRead, error) {
		accepted, err := h.readAcceptedBinding(admitted, recordID, grant)
		if err != nil {
			return BindingSnapshot{}, nil, err
		}
		ordered, err := h.bindingOrderUnder(admitted, accepted)
		if err != nil {
			return BindingSnapshot{}, nil, err
		}
		accepted.Units = ordered
		return accepted.Clone(), nil, nil
	}
}

type bindingPreparation struct {
	host      *hostState
	realm     RealmID
	scope     preparationScope
	binding   BindingSnapshot
	reads     []bindingRead
	instances map[frame.UnitRef]*unitInstance
	created   []*unitInstance
}

type preparationScope struct {
	grant ScopeGrant
	start frame.UnitRef
}

func (s preparationScope) validate(admission Admission) error {
	if !s.grant.Valid() {
		return nil
	}
	return admission.ValidateScope(s.grant)
}

func (h *hostState) planPreparation(ctx context.Context, realm RealmID, scope preparationScope, bind activationBinding) (prepared *bindingPreparation, err error) {
	if err := h.admission.CheckAdmitted(ctx); err != nil {
		return nil, err
	}
	if err := scope.validate(h.admission); err != nil {
		return nil, err
	}
	binding, reads, err := bind(ctx)
	if err != nil {
		return nil, err
	}
	if err := scope.validate(h.admission); err != nil {
		return nil, err
	}
	preparation := &bindingPreparation{host: h, realm: realm, scope: scope, binding: binding, reads: reads, instances: make(map[frame.UnitRef]*unitInstance, len(binding.Units))}
	defer func() {
		if prepared == nil {
			if err == nil {
				err = fmt.Errorf("%w: the preparation was interrupted", ErrUnavailable)
			}
			preparation.abandon(err)
		}
	}()
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.lifetime.IsClosing() {
		return nil, errHostClosed
	}
	for _, bound := range binding.Units {
		instance, isNew, err := preparation.planInstanceLocked(bound)
		if err != nil {
			return nil, err
		}
		preparation.instances[bound.Source] = instance
		if isNew {
			preparation.created = append(preparation.created, instance)
		}
	}
	return preparation, nil
}

func (p *bindingPreparation) prepare(ctx context.Context) (*capturedPlan, error) {
	for _, instance := range p.created {
		go instance.prepare()
	}
	plan, err := p.capture(ctx)
	if err != nil {
		return nil, errors.Join(p.scope.validate(p.host.admission), err)
	}
	return plan, nil
}

func (p *bindingPreparation) capture(ctx context.Context) (*capturedPlan, error) {
	for _, bound := range p.binding.Units {
		if _, err := p.instances[bound.Source].preparation.outcome.Wait(ctx); err != nil {
			return nil, err
		}
	}
	h := p.host
	h.mu.Lock()
	defer h.mu.Unlock()
	return p.captureLocked()
}

func (p *bindingPreparation) claimStart(root frame.UnitRef, grant ScopeGrant) (RunningUnit, error) {
	h := p.host
	h.mu.Lock()
	running, err := p.instances[root].claimStartLocked(grant)
	h.mu.Unlock()
	if err != nil {
		p.abandon(err)
	}
	return running, err
}

func (p *bindingPreparation) checkUseOwner(owner frame.Lifetime) error {
	h := p.host
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.validateUseOwnerLocked(owner, maps.Values(p.instances))
}

func (p *bindingPreparation) captureLocked() (*capturedPlan, error) {
	for _, instance := range p.instances {
		if !instance.isCurrentLocked() {
			return nil, instance.ended()
		}
	}
	plan := newCapturedPlan(planHeader{owner: p.host.domain, realm: p.realm, binding: p.binding}, len(p.binding.Roots))
	plan.reads = p.reads
	for _, source := range p.binding.Roots {
		instance := p.instances[source.UnitRef]
		export, err := p.host.catalog.bound(instance, source)
		if err != nil {
			return nil, err
		}
		if err := plan.includeMember(export.catalogMember); err != nil {
			return nil, err
		}
	}
	for _, source := range p.binding.UnitRoots {
		plan.roots[source] = p.instances[source].id
	}
	if err := p.host.validatePlanLocked(plan); err != nil {
		return nil, err
	}
	return plan, nil
}

func (p *bindingPreparation) abandon(cause error) {
	h := p.host
	h.mu.Lock()
	for _, instance := range p.created {
		instance.preparation.complete(cause)
		instance.beginRetireLocked()
	}
	h.mu.Unlock()
}

func (p *bindingPreparation) planInstanceLocked(bound UnitBinding) (*unitInstance, bool, error) {
	h := p.host
	unit, installation, err := h.unitLocked(bound.Source)
	if err != nil {
		return nil, false, err
	}
	realm, err := h.realmLocked(unit.Declaration, p.realm)
	if err != nil {
		return nil, false, err
	}
	if original := h.resident.occupant(bound.Source, realm); original != nil {
		if original.isCurrentLocked() {
			if err := original.validateReuseLocked(bound, p.instances, p.scope.grant); err != nil {
				return nil, false, err
			}
			return original, false, nil
		}
		if outcome, _ := original.lifetime.CloseOutcome(); !outcome.Released {
			return nil, false, fmt.Errorf("%w: the last instance of unit %s has not released its resources", ErrInUse, bound.Source)
		}
	}
	h.nextGeneration++
	lifetime := h.domain.NewLifetime(context.WithoutCancel(h.lifetime.Context()))
	grant := p.scope.grant
	var startGrant ScopeGrant
	if bound.Source == p.scope.start {
		startGrant, grant = grant, ScopeGrant{}
	}
	preparation, err := newUnitPreparation(lifetime, bound.Source, p.reads, grant)
	if err != nil {
		lifetime.BeginClose(err)
		return nil, false, err
	}
	instance := &unitInstance{
		host:          h,
		id:            rand.Text(),
		generation:    h.nextGeneration,
		scope:         installation.scope,
		startGrant:    startGrant,
		realm:         realm,
		unit:          unit.Declaration,
		native:        unit.Setup,
		binding:       bound,
		configuration: bytes.Clone(installation.record.Configuration),
		plugin:        installation.plugin,
		lifetime:      lifetime,
		preparation:   preparation,
		withdrawn:     make(chan struct{}),
		closeReady:    make(chan struct{}),
		retired:       make(chan struct{}),
		closeCauses:   lifetime.ObserveCloseCauses(),
	}
	providers, err := instance.holdProvidersLocked(p.instances)
	if err == nil {
		err = h.registerInstanceLocked(instance, providers)
	}
	if err != nil {
		instance.preparation.complete(err)
		instance.releaseProvidersLocked()
		instance.lifetime.BeginClose(err)
		return nil, false, err
	}
	return instance, true, nil
}
