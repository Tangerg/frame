package host

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"iter"
	"slices"
	"sync/atomic"

	"github.com/Tangerg/frame/internal/operation"
	"github.com/Tangerg/frame/sdk/go"
	"github.com/samber/lo"
)

// UseConfig names the owner and scope of a root Use. Set ExecutionID when the
// Use belongs to an execution that can outlive the Host.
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

// Use is one admitted borrow of a binding. Every instance that it can reach
// stays until it has closed. The Use of a surviving execution stays protected
// until its release has been stored.
type Use struct {
	borrow *useBorrow
}

type useBorrow struct {
	id                 string
	parentID           string
	executionID        string
	realm              RealmID
	binding            BindingSnapshot
	lifetime           frame.Lifetime
	approval           *UseApproval
	admissionConcluded chan struct{}
	retirement         *operation.Retryable[struct{}]
	causes             atomic.Pointer[frame.CloseCauses]

	host          *hostState
	owner         frame.Lifetime
	scope         ScopeGrant
	members       []*publication
	index         memberIndex
	instanceHolds []instanceHold
	reachable     []*unitInstance
	stops         []func() bool
	hostResource  frame.ResourceHandle
	ownerResource frame.ResourceHandle
}

const (
	useResourcePrefix   = "use:"
	useRetirementPrefix = "use retirement:"
)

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

// InstanceRef names one instance without holding it. Withdrawn closes when the
// instance stops accepting new Uses; accepted ones can still be running.
// WaitInstanceRetired waits for its release.
type InstanceRef struct {
	ID        string
	Withdrawn <-chan struct{}
}

// RootInstance returns the instance behind one root. The reference still names
// that instance after the Use has closed.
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
	return InstanceRef{}, fmt.Errorf("%w: the Use does not hold the unit %s", ErrStaleBinding, source)
}

// Enter starts work inside the Use. It fails as soon as the Use's scope is
// fenced, even before the Use has begun to close.
func (u Use) Enter(ctx context.Context) (frame.Work, error) {
	if u.borrow == nil {
		return frame.Work{}, errNoUse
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

var errUseClosed = fmt.Errorf("%w: the Use", frame.ErrClosed)

func (u *useBorrow) validate() error {
	if u.lifetime.IsClosing() || u.host.lifetime.IsClosing() || u.owner.IsClosing() {
		return errUseClosed
	}
	if err := u.host.admission.ValidateScope(u.scope); err != nil {
		return err
	}
	for _, instance := range u.reachable {
		if instance.lifetime.IsClosing() {
			return fmt.Errorf("%w: the unit %s", frame.ErrClosed, instance.binding.Source)
		}
	}
	return nil
}

// ValidateUse checks that new work may still enter the Use. Withdrawing a Point
// member does not end the Uses that hold it.
func (h *hostState) ValidateUse(ctx context.Context, use Use) error {
	if err := frame.ContextError(ctx); err != nil {
		return err
	}
	if !use.Valid() {
		return errNoUse
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.validateUseLocked(use.borrow)
}

func (h *hostState) validateUseLocked(use *useBorrow) error {
	if use == nil || !h.useDomain.Owns(use.lifetime) {
		return errNoUse
	}
	if h.uses.byID[use.id] != use {
		return errUseClosed
	}
	return use.validate()
}

func (h *hostState) Acquire(ctx context.Context, plan BindingPlan, config UseConfig) (Use, error) {
	if !plan.Valid() {
		return Use{}, errNoPlan
	}
	realm := plan.Realm()
	if err := h.validateRootUse(realm, config); err != nil {
		return Use{}, err
	}
	return plan.plan.acquire(ctx, h, useRequest{UseConfig: config, realm: realm})
}

func (h *hostState) AcquireChild(ctx context.Context, parent Use, plan BindingPlan) (Use, error) {
	if !plan.Valid() {
		return Use{}, errNoPlan
	}
	request, err := h.childRequest(parent)
	if err != nil {
		return Use{}, err
	}
	if request.realm != plan.Realm() {
		return Use{}, fmt.Errorf("%w: the plan is for realm %q and the parent use for realm %q", frame.ErrContractMismatch, plan.Realm(), request.realm)
	}
	return plan.plan.acquire(ctx, h, request)
}

// AcquireRecord acquires the binding that Config.ReadAcceptedBinding returns
// for recordID, without resolving providers again.
func (h *hostState) AcquireRecord(ctx context.Context, realm RealmID, recordID string, config UseConfig) (Use, error) {
	if h.readAcceptedBinding == nil {
		return Use{}, fmt.Errorf("%w: AcquireRecord needs Config.ReadAcceptedBinding", frame.ErrInvalid)
	}
	if err := frame.ValidateName("record ID", recordID); err != nil {
		return Use{}, err
	}
	if err := h.validateRootUse(realm, config); err != nil {
		return Use{}, err
	}
	return h.acquireActivated(ctx, useRequest{UseConfig: config, realm: realm}, recordID, h.acceptedBinding(recordID, config.Scope))
}

func (h *hostState) validateRootUse(realm RealmID, config UseConfig) error {
	if !config.Owner.Valid() {
		return fmt.Errorf("%w: UseConfig.Owner is empty", frame.ErrInvalid)
	}
	if config.Owner.HasDomain() && !h.domain.Owns(config.Owner) {
		return fmt.Errorf("%w: the owner of a use must be the application or an instance of this host", frame.ErrInvalid)
	}
	if realm != "" {
		if err := realm.Validate(); err != nil {
			return err
		}
	}
	if config.ExecutionID != "" {
		if realm == "" || h.durable == nil {
			return fmt.Errorf("%w: a use with an execution ID needs a realm and a durable authority", frame.ErrInvalid)
		}
		return frame.ValidateName("execution ID", config.ExecutionID)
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
		parentID:           config.parentID,
		id:                 rand.Text(),
		executionID:        config.ExecutionID,
		scope:              config.Scope,
		realm:              config.realm,
		binding:            plan.binding,
		lifetime:           lifetime,
		owner:              config.Owner,
		admissionConcluded: make(chan struct{}),
		host:               h,
		members:            make([]*publication, len(plan.rootPublications)),
		index:              plan.index,
	}
	use.retirement = operation.NewRetryable(use.retire)
	use.causes.Store(lifetime.ObserveCloseCauses())
	published := false
	defer func() {
		close(use.admissionConcluded)
		if published {
			return
		}
		use.lifetime.BeginClose(err)
		// The caller does not get the Use and so cannot wait for its release.
		_, releaseErr := use.retirement.Start().Wait(context.Background())
		err = errors.Join(err, releaseErr)
	}()
	context.AfterFunc(use.lifetime.Context(), func() { use.retirement.Start() })
	err = h.admission.Admit(ctx, func(admitted context.Context) error {
		if recordID != "" {
			if err := h.checkAcceptedBinding(admitted, recordID, config.Scope, use.binding); err != nil {
				return err
			}
		}
		if err := h.admission.ValidateScope(config.Scope); err != nil {
			return err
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
		return fmt.Errorf("%w: the accepted binding of the record %s has changed", ErrStaleBinding, recordID)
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
		return fmt.Errorf("%w: MaxUses is %d", frame.ErrCapacity, h.limits.MaxUses)
	}
	for i, id := range plan.rootPublications {
		use.members[i] = h.catalog.live[id]
	}
	instances := lo.MapToSlice(plan.roots, func(_ frame.UnitRef, id string) *unitInstance { return h.resident.byID[id] })
	if err := h.validateUseOwnerLocked(use.owner, slices.Values(instances)); err != nil {
		return err
	}
	return use.holdLocked(instances)
}

func (u *useBorrow) holdLocked(roots []*unitInstance) error {
	for _, root := range roots {
		hold, err := root.hold()
		if err != nil {
			return err
		}
		u.instanceHolds = append(u.instanceHolds, hold)
		u.stops = append(u.stops, hold.onInstanceCancel(func(cause error) { u.lifetime.BeginClose(cause) }))
	}
	u.reachable = uniteGraphs(u.instanceHolds)
	for _, instance := range u.reachable {
		if !instance.accepts(u.scope) {
			return instance.otherScope()
		}
	}
	return nil
}

func (h *hostState) validateUseOwnerLocked(owner frame.Lifetime, instances iter.Seq[*unitInstance]) error {
	if applicationOwned := !owner.HasDomain(); applicationOwned {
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
			return fmt.Errorf("%w: the use would hold an instance that depends on its owner", ErrDependencyCycle)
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

func (a activeUses) remove(use *useBorrow) {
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
	use.approval = &approval
	state, err := h.admission.commit("the use approval", func() (CommitState, error) {
		return h.durable.ApproveUse(admitted, approval.clone())
	})
	if state == NotCommitted {
		use.approval = nil
	}
	return err
}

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
