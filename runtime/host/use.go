package host

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"iter"
	"slices"
	"sync/atomic"

	"github.com/Tangerg/frame/sdk/go"
	"github.com/samber/lo"
)

// UseConfig names the owner and scope of a root Use. Set ExecutionID when the
// Use is delegated to an execution that can outlive the Host.
type UseConfig struct {
	Owner       frame.Lifetime
	Scope       ScopeGrant
	ExecutionID string
}

type useRequest struct {
	UseConfig
	realm    RealmID
	parentID string
}

// Use is one admitted borrow of an exact binding. It holds every instance it
// may reach until its own Lifetime has released, and a surviving execution's
// Use stays protected until its release has been durably settled.
type Use struct {
	borrow *useBorrow
}

// Copies retain the original borrow; only its retirement clears held objects.
type useBorrow struct {
	id          string
	parentID    string
	executionID string
	realm       RealmID
	binding     BindingSnapshot
	lifetime    frame.Lifetime
	approval    *UseApproval
	// initialized is closed once admission has published or refused the Use;
	// retirement reads no admission-written field before then.
	initialized chan struct{}
	retirement  *frame.Retryable[struct{}]
	// causes keeps the original close failures until this Use has retired.
	causes atomic.Pointer[frame.CloseCauses]

	// Host.mu guards the fields below. Retirement clears them only after the
	// Use's Lifetime has released, so work inside the Use may read them.
	host          *hostState
	owner         frame.Lifetime
	scope         ScopeGrant
	members       []*publication
	index         memberIndex
	instanceHolds []instanceHold
	// reach names each instance of the held graphs once, because every admission
	// inside the Use checks them all.
	reach         []*unitInstance
	stops         []func() bool
	hostResource  frame.ResourceHandle
	ownerResource frame.ResourceHandle
}

const (
	useResourcePrefix   = "use:"
	useRetirementPrefix = "use retirement:"
)

// Valid reports whether the handle names an admitted borrow; the zero Use does not.
func (u Use) Valid() bool { return u.borrow != nil }

func (u Use) ID() string {
	if u.borrow == nil {
		return ""
	}
	return u.borrow.id
}

func (u Use) Context() context.Context {
	if u.borrow == nil {
		return nil
	}
	return u.borrow.lifetime.Context()
}

func (u Use) Lifetime() frame.Lifetime {
	if u.borrow == nil {
		return frame.Lifetime{}
	}
	return u.borrow.lifetime
}

func (u Use) Binding() BindingSnapshot {
	if u.borrow == nil {
		return BindingSnapshot{}
	}
	return u.borrow.binding.Clone()
}

func (u Use) Realm() RealmID {
	if u.borrow == nil {
		return ""
	}
	return u.borrow.realm
}

func (u Use) Sources() []frame.ExportRef {
	if u.borrow == nil {
		return nil
	}
	return slices.Clone(u.borrow.binding.Roots)
}

func (u *useBorrow) publication(source frame.ExportRef) *publication {
	i, ok := u.index.bySource[exportKeyOf(source)]
	if !ok || u.members[i].source.Contract != source.Contract {
		return nil
	}
	return u.members[i]
}

// InstanceRef observes one execution without holding its resources.
// Withdrawn closes when the Host stops admitting new Uses of this instance.
// Existing Uses can still be draining. WaitInstanceRetired joins final release.
type InstanceRef struct {
	ID        string
	Withdrawn <-chan struct{}
}

// RootInstance identifies the original root held by this Use. The reference
// remains bound to that execution after the Use closes, even across replacement.
func (u Use) RootInstance(ctx context.Context, source frame.UnitRef) (InstanceRef, error) {
	work, err := u.Enter(ctx)
	if err != nil {
		return InstanceRef{}, err
	}
	defer work.Finish()
	for _, hold := range u.borrow.instanceHolds {
		instance := hold.instance
		if instance.binding.Source == source {
			return InstanceRef{ID: instance.id, Withdrawn: instance.withdrawn}, nil
		}
	}
	return InstanceRef{}, ErrStaleBinding
}

// Enter retains this Use's resources and checks its original grant before new
// work begins, even while asynchronous retirement has not observed a fence.
func (u Use) Enter(ctx context.Context) (frame.Work, error) {
	if u.borrow == nil {
		return frame.Work{}, frame.ErrInvalid
	}
	return u.borrow.enter(ctx)
}

func (u *useBorrow) enter(ctx context.Context) (frame.Work, error) {
	work, err := u.lifetime.Enter(ctx)
	if err != nil {
		return frame.Work{}, err
	}
	if err := u.validate(); err != nil {
		work.Finish()
		return frame.Work{}, err
	}
	return work, nil
}

// Cancellation notifications start cleanup; admission reads the original
// owners directly. A draining instance can still serve its accepted Uses.
func (u *useBorrow) validate() error {
	if u.lifetime.IsClosing() || u.host.lifetime.IsClosing() || u.owner.IsClosing() {
		return frame.ErrClosed
	}
	if err := u.host.admission.ValidateScope(u.scope); err != nil {
		return err
	}
	for _, instance := range u.reach {
		if instance.lifetime.IsClosing() {
			return frame.ErrClosed
		}
	}
	return nil
}

// ValidateUse checks the original accepted permission. Withdrawal of a Point
// member does not rewrite this Use or require durable reconstruction identity.
func (h *hostState) ValidateUse(ctx context.Context, use Use) error {
	if err := frame.ContextError(ctx); err != nil {
		return err
	}
	if !use.Valid() {
		return frame.ErrInvalid
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.validateUseLocked(use.borrow)
}

func (h *hostState) validateUseLocked(use *useBorrow) error {
	if use == nil || !h.useDomain.Owns(use.lifetime) {
		return frame.ErrInvalid
	}
	if h.uses.byID[use.id] != use {
		return frame.ErrClosed
	}
	return use.validate()
}

func (h *hostState) Acquire(ctx context.Context, plan BindingPlan, config UseConfig) (Use, error) {
	if !plan.Valid() {
		return Use{}, frame.ErrInvalid
	}
	realm := plan.Realm()
	if err := h.validateRootUse(realm, config); err != nil {
		return Use{}, err
	}
	return plan.plan.acquire(ctx, h, useRequest{UseConfig: config, realm: realm})
}

func (h *hostState) AcquireChild(ctx context.Context, parent Use, plan BindingPlan) (Use, error) {
	if !plan.Valid() {
		return Use{}, frame.ErrInvalid
	}
	request, err := h.childRequest(parent)
	if err != nil {
		return Use{}, err
	}
	if request.realm != plan.Realm() {
		return Use{}, frame.ErrContractMismatch
	}
	return plan.plan.acquire(ctx, h, request)
}

// AcquireRecord restores the original owner's committed graph without rerunning
// selection. A serialized plan snapshot alone cannot authorize this path.
func (h *hostState) AcquireRecord(ctx context.Context, realm RealmID, recordID string, config UseConfig) (Use, error) {
	if h.readAcceptedBinding == nil || !frame.ValidName(recordID) {
		return Use{}, frame.ErrInvalid
	}
	if err := h.validateRootUse(realm, config); err != nil {
		return Use{}, err
	}
	return h.acquireActivated(ctx, useRequest{UseConfig: config, realm: realm}, recordID, h.acceptedBinding(recordID, config.Scope))
}

func (h *hostState) AcquireUnit(ctx context.Context, realm RealmID, root frame.UnitRef, config UseConfig) (Use, error) {
	if err := h.validateRootUse(realm, config); err != nil {
		return Use{}, err
	}
	plan, err := h.plan(ctx, realm, nil, nil, []frame.UnitRef{root})
	if err != nil {
		return Use{}, err
	}
	return plan.acquire(ctx, h, useRequest{UseConfig: config, realm: realm})
}

func (h *hostState) validateRootUse(realm RealmID, config UseConfig) error {
	if !config.Owner.Valid() {
		return frame.ErrInvalid
	}
	if config.Owner.HasDomain() && !h.domain.Owns(config.Owner) {
		return fmt.Errorf("%w: root use requires an application or local instance lifetime", frame.ErrInvalid)
	}
	if realm != "" {
		if err := realm.Validate(); err != nil {
			return err
		}
	}
	if config.ExecutionID != "" {
		if realm == "" || h.durable == nil {
			return fmt.Errorf("%w: surviving execution requires a realm and durable authority", frame.ErrInvalid)
		}
		return frame.ValidateName("execution identity", config.ExecutionID)
	}
	return nil
}

func (h *hostState) childRequest(parent Use) (useRequest, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.validateUseLocked(parent.borrow); err != nil {
		return useRequest{}, err
	}
	p := parent.borrow
	return useRequest{
		UseConfig: UseConfig{Owner: p.lifetime, Scope: p.scope, ExecutionID: p.executionID},
		realm:     p.realm,
		parentID:  p.id,
	}, nil
}

// acquireActivated prepares the graph inside the owner's work, so closing the
// owner cancels the preparation it is waiting for.
func (h *hostState) acquireActivated(ctx context.Context, config useRequest, recordID string, bind activationBinding) (Use, error) {
	work, err := config.Owner.Enter(ctx)
	if err != nil {
		return Use{}, err
	}
	defer work.Finish()
	if err := h.admission.ValidateScope(config.Scope); err != nil {
		return Use{}, err
	}
	var preparation *bindingPreparation
	err = h.admission.Admit(work.Context(), func(admitted context.Context) error {
		var err error
		preparation, err = h.planPreparation(admitted, config.realm, preparationScope{grant: config.Scope}, bind)
		if err != nil {
			return err
		}
		if err := preparation.checkUseOwner(config.Owner); err != nil {
			preparation.abandon(err)
			return err
		}
		return nil
	})
	if err != nil {
		return Use{}, err
	}
	plan, err := preparation.prepare(work.Context())
	if err != nil {
		return Use{}, err
	}
	return h.acquirePrepared(work.Context(), plan, config, recordID)
}

func (h *hostState) acquirePrepared(ctx context.Context, plan *capturedPlan, config useRequest, recordID string) (_ Use, err error) {
	lifetime := h.useDomain.NewLifetime(context.WithoutCancel(ctx))
	use := &useBorrow{
		parentID:    config.parentID,
		id:          rand.Text(),
		executionID: config.ExecutionID,
		scope:       config.Scope,
		realm:       config.realm,
		binding:     plan.binding,
		lifetime:    lifetime,
		owner:       config.Owner,
		initialized: make(chan struct{}),
		host:        h,
		members:     make([]*publication, len(plan.publicationIDs)),
		index:       plan.index,
	}
	use.retirement = frame.NewRetryable(use.retire)
	use.causes.Store(lifetime.ObserveCloseCauses())
	published := false
	defer func() {
		close(use.initialized)
		if !published {
			use.lifetime.BeginClose(err)
		}
	}()
	context.AfterFunc(use.lifetime.Context(), func() { use.retirement.Start() })
	err = h.admission.Admit(ctx, func(admitted context.Context) error {
		if err := h.admission.ValidateScope(config.Scope); err != nil {
			return err
		}
		if recordID != "" {
			if err := h.checkAcceptedBinding(admitted, recordID, config.Scope, use.binding); err != nil {
				return err
			}
			// Fencing never waits for admission. Recheck after the stored read so
			// a scope fenced meanwhile writes no protection.
			if err := h.admission.ValidateScope(config.Scope); err != nil {
				return err
			}
		}
		if err := h.attachPlanMembers(use, plan); err != nil {
			return err
		}
		if err := h.reserveUse(use); err != nil {
			return err
		}
		if err := h.protectUse(admitted, use); err != nil {
			return err
		}
		if err := use.validate(); err != nil {
			return err
		}
		if err := frame.ContextError(admitted); err != nil {
			return err
		}
		return h.admission.RecoveryError()
	})
	if err != nil {
		return Use{}, err
	}
	published = true
	return Use{borrow: use}, nil
}

func (h *hostState) checkAcceptedBinding(admitted context.Context, recordID string, scope ScopeGrant, binding BindingSnapshot) error {
	accepted, err := h.readAcceptedBinding(admitted, recordID, scope)
	if err != nil {
		return err
	}
	if !binding.sameIdentity(accepted) {
		return ErrStaleBinding
	}
	return nil
}

func (h *hostState) attachPlanMembers(use *useBorrow, plan *capturedPlan) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.validatePlanLocked(plan); err != nil {
		return err
	}
	if len(h.uses.byID) >= h.limits.MaxUses {
		return fmt.Errorf("%w: active uses", frame.ErrCapacity)
	}
	for i, id := range plan.publicationIDs {
		use.members[i] = h.catalog.live[id]
	}
	instances := lo.MapToSlice(plan.roots, func(_ frame.UnitRef, id string) *unitInstance { return h.resident.byID[id] })
	if err := h.validateUseOwnerLocked(use.owner, slices.Values(instances)); err != nil {
		return err
	}
	return use.holdLocked(instances)
}

// holdLocked holds the roots of this Use, whose frozen graphs cannot change
// until it releases them.
func (u *useBorrow) holdLocked(roots []*unitInstance) error {
	for _, root := range roots {
		hold, err := root.hold()
		if err != nil {
			return err
		}
		u.instanceHolds = append(u.instanceHolds, hold)
		u.stops = append(u.stops, hold.onInstanceCancel(func(cause error) { u.lifetime.BeginClose(cause) }))
	}
	u.reach = uniteGraphs(u.instanceHolds)
	for _, instance := range u.reach {
		if !instance.accepts(u.scope) {
			return ErrFenced
		}
	}
	return nil
}

// validateUseOwnerLocked refuses an owner that the held instances already
// depend on: the owner would wait for this Use, which waits for them. Edges
// come from the original holds and the admitted Uses of each reached lifetime,
// so the walk costs the held graph, not every instance and Use of the Host.
func (h *hostState) validateUseOwnerLocked(owner frame.Lifetime, instances iter.Seq[*unitInstance]) error {
	// Edges only reach instance and Use lifetimes. Neither can be an
	// application lifetime, including the Host's own lifetime.
	if !owner.HasDomain() {
		return nil
	}
	type holder struct {
		lifetime frame.Lifetime
		holds    []instanceHold
	}
	var pending []holder
	for instance := range instances {
		pending = append(pending, holder{instance.lifetime, instance.providerHolds})
	}
	visited := make(map[frame.LifetimeID]bool)
	for len(pending) > 0 {
		current := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		id := current.lifetime.Identity()
		if id == owner.Identity() {
			return fmt.Errorf("%w: use owner depends on its held instances", ErrDependencyCycle)
		}
		if visited[id] {
			continue
		}
		visited[id] = true
		for _, hold := range current.holds {
			pending = append(pending, holder{hold.instance.lifetime, hold.instance.providerHolds})
		}
		for use := range h.uses.byOwner[id] {
			pending = append(pending, holder{use.lifetime, use.instanceHolds})
		}
	}
	return nil
}

// activeUses retains each Use until retirement and projects its owner and
// exact binding dependencies at the same transition.
type activeUses struct {
	byID           map[string]*useBorrow
	byOwner        groupedIndex[frame.LifetimeID, *useBorrow, struct{}]
	byInstallation bindingDependents[*useBorrow]
}

func newActiveUses() activeUses {
	return activeUses{
		byID:           make(map[string]*useBorrow),
		byOwner:        make(groupedIndex[frame.LifetimeID, *useBorrow, struct{}]),
		byInstallation: make(bindingDependents[*useBorrow]),
	}
}

func (a activeUses) add(use *useBorrow) {
	a.byID[use.id] = use
	a.byOwner.put(use.ownerResource.OwnerID(), use, struct{}{})
	a.byInstallation.add(use, use.binding)
}

// remove accepts a Use that admission refused before it was added.
func (a activeUses) remove(use *useBorrow) {
	if a.byID[use.id] != use {
		return
	}
	delete(a.byID, use.id)
	a.byOwner.remove(use.ownerResource.OwnerID(), use)
	a.byInstallation.remove(use, use.binding)
}

func (a activeUses) conflict(id frame.InstallationID) *InstallationUseConflict {
	for use, unit := range a.byInstallation[id] {
		return &InstallationUseConflict{useID: use.id, dependency: unit.Source.ReleaseRef, binding: use.binding}
	}
	return nil
}

// protectUse records a surviving execution's Use approval before it is
// published, so a restart can still account for it.
func (h *hostState) protectUse(admitted context.Context, use *useBorrow) error {
	if use.executionID == "" {
		return nil
	}
	instanceIDs := lo.Map(use.instanceHolds, func(hold instanceHold, _ int) string { return hold.instance.id })
	slices.Sort(instanceIDs)
	approval := UseApproval{
		ID:              use.id,
		ParentID:        use.parentID,
		ExecutionID:     use.executionID,
		Instances:       instanceIDs,
		Realm:           use.realm,
		Scope:           use.scope.WireID(),
		ScopeGeneration: use.scope.Generation(),
		Epoch:           h.Epoch(),
		Binding:         use.binding,
	}
	concluded := false
	defer func() {
		if !concluded {
			h.admission.RequireRecovery(fmt.Errorf("%w: use approval interrupted", ErrRecoveryRequired))
		}
	}()
	use.approval = &approval
	state, err := h.durable.ApproveUse(admitted, approval.clone())
	concluded = true
	switch state {
	case Committed:
		return err
	case NotCommitted:
		use.approval = nil
		if err == nil {
			err = fmt.Errorf("%w: use approval refused", ErrUnavailable)
		}
		return err
	default:
		err = errors.Join(ErrRecoveryRequired, err)
		h.admission.RequireRecovery(err)
		return err
	}
}

// The original Use must remain reachable if approval succeeds but publication
// fails. Both lifetimes reserve its cleanup before durable protection begins.
func (h *hostState) reserveUse(use *useBorrow) error {
	instances := lo.Map(use.instanceHolds, func(hold instanceHold, _ int) frame.ResourceHandle { return hold.instance.resource })
	var ownerDependencies []frame.ResourceHandle
	if use.owner == h.lifetime {
		ownerDependencies = instances
	} else {
		hostResource, err := use.reserveOwner(h.lifetime, instances...)
		if err != nil {
			return err
		}
		use.hostResource = hostResource
	}
	ownerResource, err := use.reserveOwner(use.owner, ownerDependencies...)
	if err != nil {
		return err
	}
	use.ownerResource = ownerResource
	h.mu.Lock()
	defer h.mu.Unlock()
	h.uses.add(use)
	use.stops = append(use.stops, context.AfterFunc(use.scope.context, func() { use.lifetime.BeginClose(ErrFenced) }))
	return nil
}

// Parent cancellation revokes permission even before its resource-close
// callbacks run. The reservation still waits for this Use's actual settlement.
func (u *useBorrow) reserveOwner(owner frame.Lifetime, dependencies ...frame.ResourceHandle) (frame.ResourceHandle, error) {
	resource, err := owner.Own(frame.Resource{
		Name:   useResourcePrefix + u.id,
		Cancel: func(cause error) { u.lifetime.BeginClose(cause) },
		Close: func(ctx context.Context) (frame.ReleaseState, error) {
			outcome, err := u.join(ctx, u.retirement.Start(), u.causes.Load())
			return outcome.ResourceState(err)
		},
	}, dependencies...)
	if err != nil {
		return frame.ResourceHandle{}, err
	}
	ctx := owner.Context()
	u.stops = append(u.stops, context.AfterFunc(ctx, func() { u.lifetime.BeginClose(context.Cause(ctx)) }))
	return resource, nil
}
