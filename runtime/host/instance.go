package host

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/Tangerg/frame/internal/operation"
	"github.com/Tangerg/frame/sdk/go"
	"github.com/samber/lo"
)

type InstanceState string

const (
	Preparing   InstanceState = "preparing"
	Ready       InstanceState = "ready"
	Draining    InstanceState = "draining"
	Closing     InstanceState = "closing"
	CloseFailed InstanceState = "closeFailed"
	Closed      InstanceState = "closed"
)

func (InstanceState) JSONSchemaEnum() []string {
	return []string{string(Preparing), string(Ready), string(Draining), string(Closing), string(CloseFailed), string(Closed)}
}

type InstanceObservation struct {
	ID                string
	Generation        uint64
	Source            frame.UnitRef
	Realm             RealmID
	State             InstanceState
	ConsumerInstances []string
	Uses              []string
	Failure           error
	Close             *frame.CloseOutcome
}

type instanceSlot struct {
	installation frame.InstallationID
	unit         frame.UnitID
	realm        RealmID
}

func slotOf(source frame.UnitRef, realm RealmID) instanceSlot {
	return instanceSlot{installation: source.InstallationID, unit: source.UnitID, realm: realm}
}

type residentInstances struct {
	byID           map[string]*unitInstance
	bySlot         map[instanceSlot]*unitInstance
	byInstallation bindingDependents[*unitInstance]
}

func (r residentInstances) occupant(source frame.UnitRef, realm RealmID) *unitInstance {
	return r.bySlot[slotOf(source, realm)]
}

func (r residentInstances) current(source frame.UnitRef, realm RealmID) *unitInstance {
	instance := r.occupant(source, realm)
	if instance == nil || !instance.isCurrentLocked() || instance.binding.Source != source {
		return nil
	}
	return instance
}

func (r residentInstances) add(instance *unitInstance) {
	r.byID[instance.id] = instance
	r.bySlot[slotOf(instance.binding.Source, instance.realm)] = instance
	r.byInstallation.add(instance, instance.snapshot)
}

func (r residentInstances) remove(instance *unitInstance) {
	delete(r.byID, instance.id)
	slot := slotOf(instance.binding.Source, instance.realm)
	if r.bySlot[slot] == instance {
		delete(r.bySlot, slot)
	}
	r.byInstallation.remove(instance, instance.snapshot)
}

type instanceHold struct {
	instance *unitInstance
	work     frame.Work
}

func (i *unitInstance) hold() (instanceHold, error) {
	work, err := i.lifetime.Hold()
	if err != nil {
		return instanceHold{}, err
	}
	return instanceHold{instance: i, work: work}, nil
}

func (h instanceHold) onInstanceCancel(cancel func(error)) func() bool {
	ctx := h.instance.lifetime.Context()
	return context.AfterFunc(ctx, func() { cancel(context.Cause(ctx)) })
}

type unitInstance struct {
	host          *hostState
	id            string
	generation    uint64
	scope         ScopeGrant
	realm         RealmID
	unit          frame.UnitDeclaration
	binding       UnitBinding
	snapshot      BindingSnapshot
	configuration []byte
	plugin        frame.Plugin
	native        frame.SetupFunc
	lifetime      frame.Lifetime
	resource      frame.ResourceHandle
	providerHolds []instanceHold
	graph         []*unitInstance
	graphRealm    RealmID
	stops         []func() bool

	startGrant  ScopeGrant
	startClaims map[*startClaim]struct{}

	preparation unitPreparation

	withdrawn   chan struct{}
	closeReady  chan struct{}
	retired     chan struct{}
	closeCauses *frame.CloseCauses
}

const instanceResourcePrefix = "unit:"

func instanceResourceName(id string) string { return instanceResourcePrefix + id }

func (i *unitInstance) isCurrentLocked() bool {
	select {
	case <-i.withdrawn:
		return false
	default:
		return true
	}
}

func (i *unitInstance) grant() ScopeGrant {
	if i.startGrant.Valid() {
		return i.startGrant
	}
	return i.scope
}

func (i *unitInstance) validateServingLocked() error {
	if i.preparation.pending() {
		return fmt.Errorf("%w: unit %s is still being prepared", ErrUnavailable, i.binding.Source)
	}
	return i.validateCurrentLocked()
}

func (i *unitInstance) accepts(grant ScopeGrant) bool {
	return !i.startGrant.Valid() || i.startGrant == grant
}

func (i *unitInstance) otherScope() error {
	return fmt.Errorf("%w: the unit %s was started for another scope", ErrFenced, i.binding.Source)
}

func (i *unitInstance) ended() error {
	return fmt.Errorf("%w: the unit %s has ended", ErrStaleBinding, i.binding.Source)
}

func (i *unitInstance) validateReuseLocked(binding UnitBinding, providers map[frame.UnitRef]*unitInstance, grant ScopeGrant) error {
	if !i.accepts(grant) {
		return i.otherScope()
	}
	if !i.binding.equal(binding) {
		return fmt.Errorf("%w: unit %s already runs with other providers or another configuration", ErrInUse, i.binding.Source)
	}
	for _, hold := range i.providerHolds {
		if providers[hold.instance.binding.Source] != hold.instance {
			return fmt.Errorf("%w: unit %s still uses an earlier instance of %s", ErrInUse, i.binding.Source, hold.instance.binding.Source)
		}
	}
	return nil
}

func (i *unitInstance) observationLocked() InstanceObservation {
	observation := InstanceObservation{ID: i.id, Generation: i.generation, Source: i.binding.Source, Realm: i.realm, State: Preparing}
	if !i.preparation.pending() {
		observation.State = Ready
		_, observation.Failure = i.preparation.outcome.Wait(context.Background())
	}
	if !i.isCurrentLocked() {
		observation.State = Draining
	}
	if outcome, closing := i.lifetime.CloseOutcome(); closing {
		observation.Close = &outcome
		switch {
		case outcome.Released:
			observation.State = Closed
		case len(outcome.Failures) > 0:
			observation.State = CloseFailed
		default:
			observation.State = Closing
		}
	}
	return observation
}

func (i *unitInstance) holdProvidersLocked(planned map[frame.UnitRef]*unitInstance) ([]frame.ResourceHandle, error) {
	var resources []frame.ResourceHandle
	held := make(map[*unitInstance]bool)
	for _, requirement := range i.binding.Imports {
		for _, source := range requirement.Providers {
			if source.UnitRef == i.binding.Source {
				continue
			}
			provider := planned[source.UnitRef]
			if provider == nil {
				return nil, fmt.Errorf("%w: unit %s comes before its provider %s", frame.ErrInvalid, i.binding.Source, source.UnitRef)
			}
			if held[provider] {
				continue
			}
			held[provider] = true
			hold, err := provider.hold()
			if err != nil {
				return nil, err
			}
			i.providerHolds = append(i.providerHolds, hold)
			resources = append(resources, provider.resource)
		}
	}
	i.freezeGraph()
	return resources, nil
}

func uniteGraphs(holds []instanceHold) []*unitInstance {
	var united []*unitInstance
	seen := make(map[*unitInstance]bool)
	for _, hold := range holds {
		for _, instance := range hold.instance.graph {
			if !seen[instance] {
				seen[instance] = true
				united = append(united, instance)
			}
		}
	}
	return united
}

func (i *unitInstance) freezeGraph() {
	i.graphRealm = i.realm
	for _, hold := range i.providerHolds {
		i.graphRealm = cmp.Or(i.graphRealm, hold.instance.graphRealm)
	}
	i.graph = append(uniteGraphs(i.providerHolds), i)
	source := i.binding.Source
	i.snapshot = BindingSnapshot{
		Roots: lo.Map(i.unit.Exports, func(export frame.ExportDeclaration, _ int) frame.ExportRef {
			return source.Export(export.Name, export.Contract)
		}),
		UnitRoots: []frame.UnitRef{source},
		Units:     lo.Map(i.graph, func(instance *unitInstance, _ int) UnitBinding { return instance.binding }),
	}
}

func (i *unitInstance) releaseProvidersLocked() {
	for _, stop := range i.stops {
		stop()
	}
	for _, hold := range i.providerHolds {
		hold.work.Finish()
	}
	i.stops = nil
	i.providerHolds = nil
	i.graph = nil
}

func (i *unitInstance) validateCurrentLocked() error {
	h := i.host
	if h.lifetime.IsClosing() || !i.isCurrentLocked() || i.preparation.grant.fenced() {
		return i.ended()
	}
	for _, instance := range i.graph {
		if instance.lifetime.IsClosing() {
			return fmt.Errorf("%w: %w: the unit %s", ErrStaleBinding, frame.ErrClosed, instance.binding.Source)
		}
		if instance.startGrant.fenced() {
			return instance.ended()
		}
	}
	if i.preparation.pending() {
		if _, err := i.importsLocked(); err != nil {
			return err
		}
	}
	return h.validateBindingReadsLocked(i.preparation.reads)
}

func (i *unitInstance) validateCurrent(ctx context.Context) error {
	return i.host.admission.Admit(ctx, func(context.Context) error {
		i.host.mu.Lock()
		defer i.host.mu.Unlock()
		return i.validateCurrentLocked()
	})
}

func (i *unitInstance) revoke(cause error) {
	i.lifetime.Cancel(cause)
	i.beginRetire()
}

func (i *unitInstance) beginRetire() {
	h := i.host
	h.mu.Lock()
	defer h.mu.Unlock()
	i.beginRetireLocked()
}

func (i *unitInstance) beginRetireLocked() {
	if !i.isCurrentLocked() {
		return
	}
	for dependent := range i.host.resident.byInstallation[i.binding.Source.InstallationID] {
		if slices.Contains(dependent.graph, i) {
			dependent.withdrawLocked()
		}
	}
}

func (i *unitInstance) withdrawLocked() {
	if !i.isCurrentLocked() {
		return
	}
	close(i.withdrawn)
	i.host.catalog.withdrawInstance(i)
	if i.preparation.pending() {
		i.lifetime.Cancel(fmt.Errorf("%w: %w: the unit %s", ErrStaleBinding, frame.ErrClosed, i.binding.Source))
	}
	causes := i.closeCauses
	go func() {
		h := i.host
		i.endStartClaims()
		<-i.preparation.outcome.Done()
		// Only the end of its context can interrupt this wait, and Background does
		// not end.
		if err := i.lifetime.AwaitUnheld(context.Background()); err != nil {
			panic(err)
		}
		exit := i.lifetime.BeginClose(frame.ErrClosed)
		close(i.closeReady)
		outcome, _ := exit.WaitReleased(context.Background())
		h.mu.Lock()
		i.releaseProvidersLocked()
		h.mu.Unlock()
		_ = i.resource.ConfirmReleased(causes.Join(outcome.Err()))
		h.mu.Lock()
		h.resident.remove(i)
		i.plugin = frame.Plugin{}
		i.native = nil
		i.configuration = nil
		i.closeCauses = nil
		i.startClaims = nil
		close(i.retired)
		h.mu.Unlock()
	}()
}

func (i *unitInstance) awaitExit(ctx context.Context) (frame.CloseOutcome, error) {
	if _, err := operation.Await(ctx, i.closeReady); err != nil {
		return frame.CloseOutcome{}, err
	}
	return i.lifetime.Close(ctx)
}

func (h *hostState) registerInstanceLocked(instance *unitInstance, providers []frame.ResourceHandle) error {
	causes := instance.closeCauses
	resource, err := h.lifetime.Own(frame.Resource{
		Name:   instanceResourceName(instance.id),
		Cancel: instance.revoke,
		Close: func(ctx context.Context) (frame.ReleaseState, error) {
			instance.beginRetire()
			outcome, err := instance.awaitExit(ctx)
			return outcome.ResourceState(causes.Join(err))
		},
	}, providers...)
	if err != nil {
		return err
	}
	instance.resource = resource
	h.resident.add(instance)
	for _, hold := range instance.providerHolds {
		instance.stops = append(instance.stops, hold.onInstanceCancel(func(cause error) {
			instance.revoke(errors.Join(ErrStaleBinding, cause))
		}))
	}
	if instance.startGrant.Valid() {
		instance.stops = append(instance.stops, context.AfterFunc(instance.startGrant.context, func() { instance.revoke(ErrFenced) }))
	}
	if grant := instance.preparation.grant; grant.Valid() {
		instance.stops = append(instance.stops, context.AfterFunc(grant.context, instance.endPreparation))
	}
	instance.stops = append(instance.stops, context.AfterFunc(instance.lifetime.Context(), instance.beginRetire))
	return nil
}

// Retire withdraws every instance of an installation and the consumers bound to
// them. Accepted Uses keep their resources until they close.
func (h *hostState) Retire(ctx context.Context, id frame.InstallationID) error {
	return h.admission.Maintenance(ctx, func(context.Context) error {
		h.mu.Lock()
		defer h.mu.Unlock()
		for instance := range h.resident.byInstallation[id] {
			instance.withdrawLocked()
		}
		return nil
	})
}

// RetireInstance withdraws one instance and the consumers bound to it. Other
// instances of the installation keep serving.
func (h *hostState) RetireInstance(ctx context.Context, id string) error {
	return h.admission.Maintenance(ctx, func(context.Context) error {
		h.mu.Lock()
		defer h.mu.Unlock()
		instance := h.resident.byID[id]
		if instance == nil {
			return errNoInstance
		}
		instance.beginRetireLocked()
		return nil
	})
}

// WaitUnitDrain waits until the withdrawn instance of a unit has retired. It
// returns at once when there is none. A new instance can start before the
// caller acts on the result.
func (h *hostState) WaitUnitDrain(ctx context.Context, realm RealmID, installation frame.InstallationID, unit frame.UnitID) error {
	h.mu.Lock()
	original := h.resident.bySlot[instanceSlot{installation: installation, unit: unit, realm: realm}]
	if original == nil || original.isCurrentLocked() {
		h.mu.Unlock()
		return nil
	}
	retired := original.retired
	h.mu.Unlock()
	_, err := operation.Await(ctx, retired)
	return err
}

// WaitInstanceRetired returns at once when the instance has already retired.
func (h *hostState) WaitInstanceRetired(ctx context.Context, id string) error {
	h.mu.Lock()
	instance := h.resident.byID[id]
	h.mu.Unlock()
	if instance == nil {
		return nil
	}
	_, err := operation.Await(ctx, instance.retired)
	return err
}

func (h *hostState) WaitRetired(ctx context.Context, id frame.InstallationID) error {
	h.mu.Lock()
	var retiring []<-chan struct{}
	for instance := range h.resident.byInstallation[id] {
		if instance.binding.Source.InstallationID == id {
			retiring = append(retiring, instance.retired)
		}
	}
	h.mu.Unlock()
	for _, retired := range retiring {
		if _, err := operation.Await(ctx, retired); err != nil {
			return err
		}
	}
	return nil
}
