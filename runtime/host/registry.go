package host

import (
	"fmt"
	"maps"

	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

type registeredContract frame.ContractInfo

type contractRegistry map[frame.ContractKey]*registeredContract

func (r contractRegistry) lookup(ref frame.ContractRef) *registeredContract {
	admitted := r[ref.Key()]
	if admitted == nil || admitted.Ref != ref {
		return nil
	}
	return admitted
}

func (r contractRegistry) admit(definitions ...*registeredContract) error {
	pending := make(contractRegistry, len(definitions))
	for _, definition := range definitions {
		key := definition.Ref.Key()
		admitted := pending[key]
		if admitted == nil {
			admitted = r[key]
		}
		switch {
		case admitted == nil:
			pending[key] = definition
		case admitted.Ref != definition.Ref:
			return fmt.Errorf("%w: %s is already registered with another definition", frame.ErrContractMismatch, definition.Ref)
		case admitted.ValueType == nil && definition.ValueType != nil:
			pending[key] = definition
		case definition.ValueType != nil && (admitted.ValueType != definition.ValueType || admitted.MetadataType != definition.MetadataType):
			return fmt.Errorf("%w: %s is already registered with other Go types", frame.ErrContractMismatch, definition.Ref)
		}
	}
	maps.Copy(r, pending)
	return nil
}

func (h *hostState) Register(declarations ...frame.Declaration) error {
	definitions := make([]*registeredContract, 0, len(declarations))
	for _, token := range declarations {
		info, err := frame.InspectContract(token)
		if err != nil {
			return err
		}
		definitions = append(definitions, (*registeredContract)(&info))
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.lifetime.IsClosing() {
		return errHostClosed
	}
	return h.contracts.admit(definitions...)
}

func (r contractRegistry) exportDefinition(export frame.ExportValue) *registeredContract {
	definition := r.lookup(export.Contract)
	service, ok := export.Value.(frame.Service)
	if !ok || definition == nil {
		return definition
	}
	if !service.Valid() {
		return nil
	}
	if export.Contract.Mode == frame.PortableMode {
		callable := r.valueDefinition(export.Contract)
		if callable == nil || !service.Implements(callable.Capability) {
			return nil
		}
	}
	return definition
}

func (r contractRegistry) valueDefinition(ref frame.ContractRef) *registeredContract {
	definition := r.lookup(ref)
	if definition != nil && ref.Kind == frame.PointKind {
		definition = r.lookup(definition.ValueContract)
	}
	if definition == nil || definition.Ref.Kind != frame.ServiceKind {
		return nil
	}
	return definition
}

// ValueContract returns the contract to call: a service is its own, a portable
// Point names the contract of its members.
func (h *hostState) ValueContract(ref frame.ContractRef) (frame.ContractRef, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	definition := h.contracts.valueDefinition(ref)
	if definition == nil {
		return frame.ContractRef{}, noCallableContract(ref)
	}
	return definition.Ref, nil
}

func (h *hostState) Capability(ref frame.ContractRef) (frame.Capability, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	definition := h.contracts.valueDefinition(ref)
	if definition == nil || !definition.Capability.Valid() {
		return frame.Capability{}, noCallableContract(ref)
	}
	return definition.Capability, nil
}

func noCallableContract(ref frame.ContractRef) error {
	return fmt.Errorf("%w: %s is not registered as a service or as a point of services", frame.ErrContractMismatch, ref)
}

func (h *hostState) PrepareMetadata(contract frame.ContractRef, data []byte) (PreparedMetadata, error) {
	value, err := framevalue.ParseJSON(data)
	if err != nil {
		return PreparedMetadata{}, fmt.Errorf("metadata: %w", err)
	}
	h.mu.Lock()
	definition := h.contracts.lookup(contract)
	h.mu.Unlock()
	if definition == nil {
		return PreparedMetadata{}, fmt.Errorf("%w: point %s is not registered", frame.ErrContractMismatch, contract)
	}
	if err := definition.validateMetadata(value); err != nil {
		return PreparedMetadata{}, err
	}
	return PreparedMetadata{contract: contract, projectionType: definition.MetadataType, value: value}, nil
}
