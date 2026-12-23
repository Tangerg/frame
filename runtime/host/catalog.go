package host

import (
	"cmp"
	"context"
	"crypto/rand"
	"fmt"
	"reflect"
	"slices"

	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

type preparedExport struct {
	source   frame.ExportRef
	metadata framevalue.JSON
	value    any
	instance *unitInstance
}

// catalogMember is the routing identity of one publication. Snapshots share it,
// so it never changes once published and never reaches the execution: retaining
// a Snapshot cannot retain a withdrawn instance or its implementation.
type catalogMember struct {
	id              string
	revision        uint64
	source          frame.ExportRef
	metadata        framevalue.JSON
	instanceID      string
	realm           RealmID
	graphRealm      RealmID
	units           []UnitBinding
	reconstructible bool
}

func (m *catalogMember) compare(other *catalogMember) int {
	return cmp.Or(m.source.Compare(other.source), cmp.Compare(m.id, other.id))
}

// publication joins a routing identity to the prepared implementation behind it.
type publication struct {
	*catalogMember
	prepared *preparedExport
}

func newPublication(prepared *preparedExport, reconstructible bool) *publication {
	instance := prepared.instance
	return &publication{prepared: prepared, catalogMember: &catalogMember{
		id:              rand.Text(),
		source:          prepared.source,
		metadata:        prepared.metadata,
		instanceID:      instance.id,
		realm:           instance.realm,
		graphRealm:      instance.graphRealm,
		units:           instance.snapshot.Units,
		reconstructible: reconstructible,
	}}
}

// contractMembers is one committed state of a contract's membership. Every
// transition replaces the value and its sorted slice, so a Snapshot is a copy
// of this value and a revision always names the members read with it.
type contractMembers struct {
	revision uint64
	members  []*catalogMember
}

func (c contractMembers) with(member *catalogMember) contractMembers {
	i, _ := slices.BinarySearchFunc(c.members, member, (*catalogMember).compare)
	return contractMembers{revision: c.revision + 1, members: slices.Concat(c.members[:i], []*catalogMember{member}, c.members[i:])}
}

func (c contractMembers) without(member *catalogMember) contractMembers {
	i, _ := slices.BinarySearchFunc(c.members, member, (*catalogMember).compare)
	return contractMembers{revision: c.revision + 1, members: slices.Concat(c.members[:i], c.members[i+1:])}
}

// Catalog membership is indexed by ID, contract and instance export. Only
// publish and withdraw change those indexes under Host.mu.
type catalog struct {
	live            map[string]*publication
	contracts       map[frame.ContractRef]contractMembers
	byInstance      map[*unitInstance]map[string]*publication
	subscribers     map[frame.ContractRef]map[*catalogWatch]struct{}
	activeWatches   int // One slot per Watch, even when it has no contracts.
	maxPublications int
}

func newCatalog(maxPublications int) catalog {
	return catalog{
		live:            make(map[string]*publication),
		contracts:       make(map[frame.ContractRef]contractMembers),
		byInstance:      make(map[*unitInstance]map[string]*publication),
		subscribers:     make(map[frame.ContractRef]map[*catalogWatch]struct{}),
		maxPublications: maxPublications,
	}
}

func (c *catalog) reserve(publications int) error {
	if publications > c.maxPublications-len(c.live) {
		return fmt.Errorf("%w: publications", frame.ErrCapacity)
	}
	return nil
}

func (c *catalog) publish(value *publication) {
	contract, instance := value.source.Contract, value.prepared.instance
	exports := c.byInstance[instance]
	if exports == nil {
		exports = make(map[string]*publication)
		c.byInstance[instance] = exports
	}
	c.live[value.id] = value
	exports[value.source.Export] = value
	next := c.contracts[contract].with(value.catalogMember)
	value.revision = next.revision
	c.contracts[contract] = next
	c.notify(contract, next.revision)
}

func (c *catalog) withdraw(id string) bool {
	value := c.live[id]
	if value == nil {
		return false
	}
	delete(c.live, id)
	contract, instance := value.source.Contract, value.prepared.instance
	exports := c.byInstance[instance]
	delete(exports, value.source.Export)
	if len(exports) == 0 {
		delete(c.byInstance, instance)
	}
	next := c.contracts[contract].without(value.catalogMember)
	c.contracts[contract] = next
	c.notify(contract, next.revision)
	return true
}

func (c *catalog) withdrawInstance(instance *unitInstance) {
	for _, value := range c.byInstance[instance] {
		c.withdraw(value.id)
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

func (c *catalog) bound(instance *unitInstance, source frame.ExportRef) (*publication, error) {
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
		if original == nil || original.prepared != request {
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
	value := newPublication(request, false)
	if i.publicationOperations == nil {
		i.publicationOperations = make(map[string]string)
	}
	i.publicationOperations[operationID] = value.id
	catalog.publish(value)
	return value, nil
}

// Portable calls may cross Realms, but a binding has no per-provider Realm
// override. Recovery must realize the same affinity throughout the held graph.
func (m *catalogMember) reconstructionErrorIn(realm RealmID) error {
	if !m.reconstructible {
		return fmt.Errorf("%w: dynamic publication has no stable reconstruction contract", frame.ErrInvalid)
	}
	if m.graphRealm != "" && m.graphRealm != realm {
		return fmt.Errorf("%w: captured provider graph belongs to another realm", frame.ErrInvalid)
	}
	return nil
}

type Publication struct {
	ID         string
	Source     frame.ExportRef
	InstanceID string
	Revision   uint64
}

func (m *catalogMember) view() Publication {
	return Publication{ID: m.id, Source: m.source, InstanceID: m.instanceID, Revision: m.revision}
}

func (h *hostState) prepareSetupExports(ctx context.Context, instance *unitInstance, exports []frame.ExportValue) ([]*publication, error) {
	declared := instance.unit.Exports
	ordered, err := OrderExports(declared, exports)
	if err != nil {
		return nil, err
	}
	result := make([]*publication, 0, len(ordered))
	for i, export := range ordered {
		value, err := h.prepareExport(ctx, instance, export)
		if err != nil {
			return nil, err
		}
		result = append(result, newPublication(value, i < len(declared)))
	}
	return result, nil
}

// prepareExport admits one actual value and a detached metadata snapshot
// without holding Host.mu, because metadata decoding may be slow.
func (h *hostState) prepareExport(ctx context.Context, instance *unitInstance, export frame.ExportValue) (*preparedExport, error) {
	h.mu.Lock()
	definition := h.contracts.exportDefinition(export)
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
	} else if export.Contract.Kind != frame.EventKind {
		if definition.ValueType == nil {
			return nil, fmt.Errorf("%w: export has no local type binding", frame.ErrContractMismatch)
		}
		if !reflect.TypeOf(export.Value).AssignableTo(definition.ValueType) {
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

func (h *hostState) PreparePublication(ctx context.Context, instanceID string, value frame.ExportValue) (PublicationRequest, error) {
	if err := frame.ContextError(ctx); err != nil {
		return PublicationRequest{}, err
	}
	h.mu.Lock()
	instance := h.resident.byID[instanceID]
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
	if !frame.DeclaresPoint(instance.unit.Exports, value.Contract) {
		return PublicationRequest{}, frame.ErrContractMismatch
	}
	if err := value.Validate(); err != nil {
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
	if err := frame.ValidateName("publication operation", operationID); err != nil {
		return Publication{}, err
	}
	var result Publication
	err := h.admission.Admit(ctx, func(context.Context) error {
		h.mu.Lock()
		defer h.mu.Unlock()
		instance := request.instance
		if h.resident.byID[instance.id] != instance {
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
	instance := h.resident.byID[instanceID]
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
