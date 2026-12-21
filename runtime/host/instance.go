package host

import (
	"context"
	"errors"
	"fmt"
	"slices"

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

// The slot belongs to the last admitted execution across release changes.
// A successor may take the slot once the original Lifetime proves release,
// before the retiring worker removes its other indexes.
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

// The hold retains this exact instance and its provider edges until release.
// Keeping both together prevents a dependency index from naming an unheld instance.
// Cancellation follows the instance context; observing retention instead can
// wait on the consumer that cancellation must release.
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

func (hold instanceHold) onInstanceCancel(cancel func(error)) func() bool {
	ctx := hold.instance.lifetime.Context()
	return context.AfterFunc(ctx, func() { cancel(context.Cause(ctx)) })
}

// Preparation and retirement are independent: retirement can be requested
// while preparation runs and cannot rewrite its result. Host.mu guards mutation.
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
	// graph is the provider-first closure of the original holds, including
	// this instance. It cannot change while a consumer holds this instance.
	graph []*unitInstance
	stops []func() bool

	// startGrant is fixed before preparation; an empty grant is installation-scoped.
	// Only matching start claims may request retirement of a scoped instance.
	startGrant  ScopeGrant
	startClaims map[*startClaim]struct{}

	// Receipts retain the original ID after withdrawal, without retaining payloads.
	publicationOperations map[string]string

	preparation unitPreparation

	// Only this worker drains preparation and consumers. The barrier admits
	// observers to the Lifetime's close without another close owner.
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

// grant is the authority under which the setup runs: the starting grant of a
// started unit, otherwise its installation's grant.
func (i *unitInstance) grant() ScopeGrant {
	if i.startGrant.Valid() {
		return i.startGrant
	}
	return i.scope
}

func (i *unitInstance) validateServingLocked() error {
	if i.preparation.status != preparationReady {
		return errors.Join(ErrUnavailable, i.preparation.failure)
	}
	return i.validateCurrentLocked()
}

// Portable calls may cross Realms, but a binding has no per-provider Realm
// override. Recovery must realize the same affinity throughout the held graph.
func (i *unitInstance) realizesRealm(realm RealmID) bool {
	for _, instance := range i.graph {
		if instance.realm != "" && instance.realm != realm {
			return false
		}
	}
	return true
}

func (i *unitInstance) accepts(grant ScopeGrant) bool {
	return !i.startGrant.Valid() || i.startGrant == grant
}

// Planning checks providers before consumers. An equal local binding and the
// same already-checked provider instances therefore retain the original graph.
func (i *unitInstance) validateReuseLocked(binding UnitBinding, providers map[frame.UnitRef]*unitInstance, grant ScopeGrant) error {
	if !i.accepts(grant) {
		return ErrFenced
	}
	if !i.binding.equal(binding) {
		return fmt.Errorf("%w: unit already has another setup binding", ErrInUse)
	}
	for _, hold := range i.providerHolds {
		if providers[hold.instance.binding.Source] != hold.instance {
			return fmt.Errorf("%w: unit retains another provider instance", ErrInUse)
		}
	}
	return nil
}

func (i *unitInstance) observationLocked() InstanceObservation {
	failure := i.preparation.failure
	state := Preparing
	switch {
	case !i.isCurrentLocked():
		state = Draining
	case i.preparation.status == preparationReady:
		state = Ready
	}
	observation := InstanceObservation{ID: i.id, Generation: i.generation, Source: i.binding.Source, Realm: i.realm, State: state, Failure: failure}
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

// holdProvidersLocked holds every provider that the binding planned before i,
// so a provider cannot retire beneath its consumer.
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
				return nil, fmt.Errorf("%w: provider not ordered before consumer", frame.ErrInvalid)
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

// Each direct provider has already frozen its graph. Sharing a provider
// through several imports must name its execution only once in the snapshot.
func (i *unitInstance) freezeGraph() {
	seen := make(map[*unitInstance]bool)
	for _, hold := range i.providerHolds {
		for _, provider := range hold.instance.graph {
			if !seen[provider] {
				seen[provider] = true
				i.graph = append(i.graph, provider)
			}
		}
	}
	i.graph = append(i.graph, i)
	source := i.binding.Source
	i.snapshot = BindingSnapshot{
		Roots: lo.Map(i.unit.Exports, func(export frame.ExportDeclaration, _ int) frame.ExportRef {
			return source.Export(export.Name, export.Contract)
		}),
		UnitRoots: []frame.UnitRef{source},
		Units:     lo.Map(i.graph, func(instance *unitInstance, _ int) UnitBinding { return instance.binding }),
	}
}

// Provider holds protect the frozen graph even after preparation fails. They
// end at the original resource exit, or when graph registration is refused.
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
	if h.lifetime.IsClosing() || !i.isCurrentLocked() {
		return ErrStaleBinding
	}
	if grant := i.preparation.grant; grant.Valid() {
		if err := h.admission.ValidateScope(grant); err != nil {
			return err
		}
	}
	// A committed installation change revokes its original generation.
	// Checking that generation also covers release and configuration changes.
	for _, instance := range i.graph {
		if instance.lifetime.IsClosing() {
			return errors.Join(ErrStaleBinding, frame.ErrClosed)
		}
		if err := h.admission.ValidateScope(instance.scope); err != nil {
			return err
		}
		if instance.startGrant.Valid() {
			if err := h.admission.ValidateScope(instance.startGrant); err != nil {
				return err
			}
		}
	}
	if i.preparation.status == preparationPending {
		if err := i.validateImportsLocked(); err != nil {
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

// Cancellation ends permission immediately; retirement still joins the
// original preparation, consumers and resource-release evidence.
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

// Every consumer holds this provider until its own exit. Waiting for provider
// cancellation to withdraw the consumer would make each wait for the other.
// The installation index also contains unrelated units and other Realms.
// Each graph includes its own execution, so this also withdraws i.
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

// Withdrawal starts the original worker and retains the slot until its exit.
func (i *unitInstance) withdrawLocked() {
	if !i.isCurrentLocked() {
		return
	}
	close(i.withdrawn)
	i.host.catalog.withdrawInstance(i)
	causes := i.closeCauses
	go func() {
		h := i.host
		i.endStartClaims()
		h.mu.Lock()
		pending := i.preparation.status == preparationPending
		h.mu.Unlock()
		if pending {
			i.lifetime.Cancel(frame.ErrClosed)
		}
		<-i.preparation.done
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
		i.publicationOperations = nil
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
	if _, err := frame.AwaitCompletion(ctx, i.closeReady); err != nil {
		return frame.CloseOutcome{}, err
	}
	return i.lifetime.Close(ctx)
}

// registerInstanceLocked makes instance a Host resource that retires after its
// consumers, and retires it when a provider, its start grant or itself ends.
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
	instance.stops = append(instance.stops, context.AfterFunc(instance.lifetime.Context(), instance.beginRetire))
	return nil
}

// Retire withdraws every instance of an installation and its bound consumers.
// Accepted Uses keep their resources until release.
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

// RetireInstance withdraws an execution and its bound consumers, leaving
// independent executions of the same installation available.
func (h *hostState) RetireInstance(ctx context.Context, id string) error {
	return h.admission.Maintenance(ctx, func(context.Context) error {
		h.mu.Lock()
		defer h.mu.Unlock()
		instance := h.resident.byID[id]
		if instance == nil {
			return ErrUnavailable
		}
		instance.beginRetireLocked()
		return nil
	})
}

// WaitUnitDrain joins an already withdrawn occupant of this slot across
// releases. An empty slot or an active occupant returns immediately. The
// caller still needs admission to start work after this observation.
func (h *hostState) WaitUnitDrain(ctx context.Context, realm RealmID, installation frame.InstallationID, unit frame.UnitID) error {
	h.mu.Lock()
	original := h.resident.bySlot[instanceSlot{installation: installation, unit: unit, realm: realm}]
	if original == nil || original.isCurrentLocked() {
		h.mu.Unlock()
		return nil
	}
	retired := original.retired
	h.mu.Unlock()
	_, err := frame.AwaitCompletion(ctx, retired)
	return err
}

// WaitInstanceRetired joins exactly the original instance and does not wait for
// other Units or later generations of the same installation.
func (h *hostState) WaitInstanceRetired(ctx context.Context, id string) error {
	h.mu.Lock()
	instance := h.resident.byID[id]
	h.mu.Unlock()
	if instance == nil {
		return nil
	}
	_, err := frame.AwaitCompletion(ctx, instance.retired)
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
		if _, err := frame.AwaitCompletion(ctx, retired); err != nil {
			return err
		}
	}
	return nil
}
