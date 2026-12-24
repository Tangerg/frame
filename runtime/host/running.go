package host

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"sync"

	"github.com/Tangerg/frame/internal/operation"
	"github.com/Tangerg/frame/sdk/go"
)

// RunningUnit is one claim on a started unit. The unit retires when its last
// claim stops.
type RunningUnit struct {
	claim *startClaim
}

type startClaim struct {
	id      string
	hold    instanceHold
	once    sync.Once
	retired <-chan struct{}
}

// Start prepares the single root unit of plan and claims it. Fencing grant
// stops the unit.
func (h *hostState) Start(ctx context.Context, grant ScopeGrant, plan BindingPlan) (RunningUnit, error) {
	declared, err := plan.declared()
	if err != nil {
		return RunningUnit{}, err
	}
	root, err := declared.rootUnit()
	if err != nil {
		return RunningUnit{}, err
	}
	work, err := h.lifetime.Enter(ctx)
	if err != nil {
		return RunningUnit{}, err
	}
	defer work.Finish()
	if err := h.admission.ValidateScope(grant); err != nil {
		return RunningUnit{}, err
	}
	var running RunningUnit
	handedOff := false
	defer func() {
		if !handedOff && running.Valid() {
			running.claim.stop()
		}
	}()
	var preparation *bindingPreparation
	err = h.admission.Admit(work.Context(), func(admitted context.Context) error {
		var err error
		preparation, err = h.planPreparation(admitted, declared.realm, preparationScope{grant: grant, start: root}, h.plannedBinding(declared))
		if err != nil {
			return err
		}
		running, err = preparation.claimStart(root, grant)
		return err
	})
	if err != nil {
		return RunningUnit{}, err
	}
	prepared, err := preparation.prepare(work.Context())
	if err != nil {
		return RunningUnit{}, err
	}
	err = h.admission.Admit(work.Context(), func(context.Context) error {
		if err := h.admission.ValidateScope(grant); err != nil {
			return err
		}
		h.mu.Lock()
		defer h.mu.Unlock()
		return h.validatePlanLocked(prepared)
	})
	if err != nil {
		return RunningUnit{}, err
	}
	handedOff = true
	return running, nil
}

func (i *unitInstance) claimStartLocked(grant ScopeGrant) (RunningUnit, error) {
	if !i.isCurrentLocked() {
		return RunningUnit{}, i.ended()
	}
	if i.startGrant != grant {
		return RunningUnit{}, i.otherScope()
	}
	hold, err := i.hold()
	if err != nil {
		return RunningUnit{}, err
	}
	claim := &startClaim{id: i.id, hold: hold}
	if i.startClaims == nil {
		i.startClaims = make(map[*startClaim]struct{})
	}
	i.startClaims[claim] = struct{}{}
	return RunningUnit{claim: claim}, nil
}

func (i *unitInstance) releaseStart(claim *startClaim) <-chan struct{} {
	h := i.host
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(i.startClaims, claim)
	claim.hold.work.Finish()
	if len(i.startClaims) != 0 && i.isCurrentLocked() {
		return nil
	}
	i.beginRetireLocked()
	return i.retired
}

func (i *unitInstance) endStartClaims() {
	h := i.host
	h.mu.Lock()
	claims := slices.Collect(maps.Keys(i.startClaims))
	h.mu.Unlock()
	for _, claim := range claims {
		claim.stop()
	}
}

func (r RunningUnit) Valid() bool { return r.claim != nil }

func (r RunningUnit) ID() string {
	if r.claim == nil {
		return ""
	}
	return r.claim.id
}

func (r RunningUnit) Stop(ctx context.Context) error {
	if r.claim == nil {
		return fmt.Errorf("%w: the RunningUnit is empty", frame.ErrInvalid)
	}
	retired := r.claim.stop()
	if retired == nil {
		return nil
	}
	_, err := operation.Await(ctx, retired)
	return err
}

func (c *startClaim) stop() <-chan struct{} {
	c.once.Do(func() {
		c.retired = c.hold.instance.releaseStart(c)
		c.hold = instanceHold{}
	})
	return c.retired
}
