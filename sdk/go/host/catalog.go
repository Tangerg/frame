package host

import (
	"cmp"
	"context"
	"crypto/rand"
	"fmt"
	"maps"
	"reflect"
	"slices"

	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

type preparedExport struct {
	source   ExportRef
	metadata framevalue.JSON
	value    any
	instance *unitInstance
}

type publication struct {
	*preparedExport
	id              string
	revision        uint64
	reconstructible bool
}

type contractMembers struct {
	revision uint64
	members  map[*publication]struct{}
}

// Catalog membership is indexed by ID, contract and instance export. Only
// publish and withdraw change those indexes under Host.mu.
type catalog struct {
	live            map[string]*publication
	contracts       map[ContractRef]*contractMembers
	byInstance      map[*unitInstance]map[string]*publication
	watches         map[*catalogWatch]struct{}
	maxPublications int
}

func newCatalog(maxPublications int) catalog {
	return catalog{
		live: make(map[string]*publication), contracts: make(map[ContractRef]*contractMembers),
		byInstance: make(map[*unitInstance]map[string]*publication),
		watches:    make(map[*catalogWatch]struct{}), maxPublications: maxPublications,
	}
}

func (c *catalog) reserve(publications int) error {
	if publications > c.maxPublications-len(c.live) {
		return fmt.Errorf("%w: publications", frame.ErrCapacity)
	}
	return nil
}

func (c *catalog) revision(contract ContractRef) uint64 {
	if members := c.contracts[contract]; members != nil {
		return members.revision
	}
	return 0
}

func (c *catalog) members(contract ContractRef) []*publication {
	members := c.contracts[contract]
	if members == nil {
		return nil
	}
	return slices.SortedFunc(maps.Keys(members.members), func(a, b *publication) int {
		return cmp.Or(a.source.compare(b.source), cmp.Compare(a.id, b.id))
	})
}

func (c *catalog) publish(value *publication) {
	contract := value.source.Contract
	members := c.contracts[contract]
	if members == nil {
		members = &contractMembers{members: make(map[*publication]struct{})}
		c.contracts[contract] = members
	}
	exports := c.byInstance[value.instance]
	if exports == nil {
		exports = make(map[string]*publication)
		c.byInstance[value.instance] = exports
	}
	c.live[value.id] = value
	exports[value.source.Export] = value
	members.members[value] = struct{}{}
	members.revision++
	value.revision = members.revision
	c.notify(contract, members.revision)
}

func (c *catalog) withdraw(id string) bool {
	value := c.live[id]
	if value == nil {
		return false
	}
	delete(c.live, id)
	exports := c.byInstance[value.instance]
	delete(exports, value.source.Export)
	if len(exports) == 0 {
		delete(c.byInstance, value.instance)
	}
	contract := value.source.Contract
	members := c.contracts[contract]
	delete(members.members, value)
	members.revision++
	c.notify(contract, members.revision)
	return true
}

func (c *catalog) withdrawInstance(instance *unitInstance) {
	for _, value := range c.byInstance[instance] {
		c.withdraw(value.id)
	}
}

func (c *catalog) notify(contract ContractRef, revision uint64) {
	for watch := range c.watches {
		if slices.Contains(watch.contracts, contract) {
			watch.deliverLocked(Change{Contract: contract, Revision: revision})
		}
	}
}

func (c *catalog) publishSetup(values []*publication) error {
	if err := c.reserve(len(values)); err != nil {
		return err
	}
	for _, value := range values {
		c.publish(value)
	}
	return nil
}

func (c *catalog) bound(instance *unitInstance, source ExportRef) (*publication, error) {
	value := c.byInstance[instance][source.Export]
	if value == nil || !value.reconstructible {
		return nil, ErrUnavailable
	}
	if value.source != source {
		return nil, frame.ErrContractMismatch
	}
	return value, nil
}

func (i *unitInstance) publish(operationID string, request *preparedExport) (*publication, error) {
	catalog := &i.host.catalog
	if id, used := i.publicationOperations[operationID]; used {
		original := catalog.live[id]
		if original == nil || original.preparedExport != request {
			return nil, ErrStaleBinding
		}
		return original, nil
	}
	if len(i.publicationOperations) >= i.host.limits.MaxPublicationOperations {
		return nil, fmt.Errorf("%w: publication operations", frame.ErrCapacity)
	}
	if err := catalog.reserve(1); err != nil {
		return nil, err
	}
	if catalog.byInstance[i][request.source.Export] != nil {
		return nil, fmt.Errorf("%w: export is already published", frame.ErrInvalid)
	}
	value := &publication{preparedExport: request, id: rand.Text()}
	if i.publicationOperations == nil {
		i.publicationOperations = make(map[string]string)
	}
	i.publicationOperations[operationID] = value.id
	catalog.publish(value)
	return value, nil
}

func (p *publication) snapshotIn(realm RealmID) snapshotMember {
	return snapshotMember{
		boundMember: p.memberBinding(realm), metadata: p.metadata, units: p.instance.snapshot.Units,
	}
}

func (p *publication) memberBinding(realm RealmID) boundMember {
	return boundMember{
		id: p.id, source: p.source, instanceID: p.instance.id,
		reconstructionError: p.reconstructionErrorIn(realm),
	}
}

func (p *publication) reconstructionErrorIn(realm RealmID) error {
	if !p.reconstructible {
		return fmt.Errorf("%w: dynamic publication has no stable reconstruction contract", frame.ErrInvalid)
	}
	if !p.instance.realizesRealm(realm) {
		return fmt.Errorf("%w: captured provider graph belongs to another realm", frame.ErrInvalid)
	}
	return nil
}

type Publication struct {
	ID         string
	Source     ExportRef
	InstanceID string
	Revision   uint64
}

func (p *publication) view() Publication {
	return Publication{ID: p.id, Source: p.source, InstanceID: p.instance.id, Revision: p.revision}
}

// The entire setup must be admitted before any member becomes visible.
func (h *hostState) prepareSetupExports(ctx context.Context, instance *unitInstance, exports []ExportValue) ([]*publication, error) {
	// A validator or metadata codec can reenter the driver that supplied the slice.
	captured := slices.Clone(exports)
	declared, err := instance.unit.admitSetupExports(captured)
	if err != nil {
		return nil, err
	}
	result := make([]*publication, 0, len(captured))
	for _, export := range captured {
		value, err := h.prepareExport(ctx, instance, export)
		if err != nil {
			return nil, err
		}
		_, reconstructible := declared[export.Name]
		result = append(result, &publication{preparedExport: value, id: rand.Text(), reconstructible: reconstructible})
	}
	return result, nil
}

func (d UnitDeclaration) admitSetupExports(exports []ExportValue) (map[string]ContractRef, error) {
	declared := make(map[string]ContractRef, len(d.Exports))
	for _, export := range d.Exports {
		declared[export.Name] = export.Contract
	}
	actual := make(map[string]bool, len(exports))
	for _, export := range exports {
		if err := validateName("export name", export.Name); err != nil {
			return nil, err
		}
		if actual[export.Name] {
			return nil, fmt.Errorf("%w: duplicate actual export", frame.ErrInvalid)
		}
		actual[export.Name] = true
		contract, found := declared[export.Name]
		if found && contract != export.Contract || !found && !DeclaresPoint(d.Exports, export.Contract) {
			return nil, fmt.Errorf("%w: actual export was not declared", frame.ErrContractMismatch)
		}
	}
	for _, declared := range d.Exports {
		if !actual[declared.Name] {
			return nil, fmt.Errorf("%w: declared export %s missing", frame.ErrContractMismatch, declared.Name)
		}
	}
	return declared, nil
}

// prepareExport admits one actual value and a detached metadata snapshot
// without holding Host.mu, because metadata decoding may be slow.
func (h *hostState) prepareExport(ctx context.Context, instance *unitInstance, export ExportValue) (*preparedExport, error) {
	h.mu.Lock()
	definition := h.contracts.lookup(export.Contract)
	driver := h.drivers[instance.unit.Profile]
	h.mu.Unlock()
	if definition == nil {
		return nil, frame.ErrContractMismatch
	}
	if validator, ok := driver.Driver.(ExportValidator); ok {
		if err := instance.validateCurrent(ctx); err != nil {
			return nil, err
		}
		if err := validator.ValidateExport(instance.id, export); err != nil {
			return nil, err
		}
	} else if export.Contract.Kind != EventKind {
		if export.Value == nil {
			return nil, fmt.Errorf("%w: nil actual export", frame.ErrContractMismatch)
		}
		if definition.goTypes.value == nil {
			return nil, fmt.Errorf("%w: export has no local type binding", frame.ErrContractMismatch)
		}
		if !reflect.TypeOf(export.Value).AssignableTo(definition.goTypes.value) {
			return nil, frame.ErrContractMismatch
		}
	}
	if err := instance.validateCurrent(ctx); err != nil {
		return nil, err
	}
	metadata, err := definition.prepareMetadata(export.Metadata)
	if err != nil {
		return nil, err
	}
	return &preparedExport{source: instance.binding.Source.Export(export.Name, export.Contract), metadata: metadata, value: export.Value, instance: instance}, nil
}

// PublicationRequest fixes one native implementation and metadata snapshot. A
// replay must retain this request because arbitrary Go values have no structural
// identity that can safely distinguish implementations, closures or pointers.
type PublicationRequest struct{ *preparedExport }

// Valid reports whether the request fixes a prepared export; the zero request does not.
func (r PublicationRequest) Valid() bool { return r.preparedExport != nil }

func (h *hostState) PreparePublication(ctx context.Context, instanceID string, value ExportValue) (PublicationRequest, error) {
	if err := frame.ContextError(ctx); err != nil {
		return PublicationRequest{}, err
	}
	h.mu.Lock()
	instance := h.allInstances[instanceID]
	err := ErrUnavailable
	var work frame.Work
	if instance != nil {
		err = instance.validateServingLocked()
		if err == nil {
			work, err = instance.lifetime.Enter(ctx)
		}
	}
	h.mu.Unlock()
	if err != nil {
		return PublicationRequest{}, err
	}
	defer work.Finish()
	if !DeclaresPoint(instance.unit.Exports, value.Contract) {
		return PublicationRequest{}, frame.ErrContractMismatch
	}
	if err := validateName("export name", value.Name); err != nil {
		return PublicationRequest{}, err
	}
	prepared, err := h.prepareExport(work.Context(), instance, value)
	if err != nil {
		return PublicationRequest{}, err
	}
	if err := instance.validateCurrent(work.Context()); err != nil {
		return PublicationRequest{}, err
	}
	return PublicationRequest{preparedExport: prepared}, nil
}

// A returned error proves this call did not publish. An earlier successful
// operation remains authoritative and can only be replayed with its request.
func (h *hostState) Publish(ctx context.Context, operationID string, request PublicationRequest) (Publication, error) {
	if request.preparedExport == nil || request.instance.host != h {
		return Publication{}, frame.ErrInvalid
	}
	if err := validateName("publication operation", operationID); err != nil {
		return Publication{}, err
	}
	var result Publication
	err := h.admission.Admit(ctx, func(context.Context) error {
		h.mu.Lock()
		defer h.mu.Unlock()
		instance := request.instance
		if h.allInstances[instance.id] != instance {
			return ErrUnavailable
		}
		if err := instance.validateServingLocked(); err != nil {
			return err
		}
		value, err := instance.publish(operationID, request.preparedExport)
		if err != nil {
			return err
		}
		result = value.view()
		return nil
	})
	return result, err
}

func (h *hostState) Publication(instanceID, operationID string) (Publication, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	instance := h.allInstances[instanceID]
	if instance == nil {
		return Publication{}, ErrUnavailable
	}
	value := h.catalog.live[instance.publicationOperations[operationID]]
	if value == nil {
		return Publication{}, ErrUnavailable
	}
	return value.view(), nil
}

func (h *hostState) Withdraw(ctx context.Context, id string) error {
	return h.admission.Maintenance(ctx, func(context.Context) error {
		h.mu.Lock()
		defer h.mu.Unlock()
		if !h.catalog.withdraw(id) {
			return ErrUnavailable
		}
		return nil
	})
}
