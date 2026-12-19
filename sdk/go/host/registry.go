package host

import (
	"maps"

	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
	"github.com/samber/lo"
)

// Each nominal key admits one exact descriptor and an optional Host-local type
// binding. Entries are immutable so metadata preparation can use one outside Host.mu.
type contractRegistry map[ContractKey]*declaration

func (r contractRegistry) lookup(ref ContractRef) *declaration {
	admitted := r[ref.Key()]
	if admitted == nil || admitted.ref != ref {
		return nil
	}
	return admitted
}

func (r contractRegistry) admit(definitions ...*declaration) error {
	pending := make(contractRegistry, len(definitions))
	for _, definition := range definitions {
		key := definition.ref.Key()
		admitted := pending[key]
		if admitted == nil {
			admitted = r[key]
		}
		switch {
		case admitted == nil:
			pending[key] = definition
		case admitted.ref != definition.ref:
			return frame.ErrContractMismatch
		case admitted.goTypes.value == nil && definition.goTypes.value != nil:
			pending[key] = definition
		case definition.goTypes.value != nil && admitted.goTypes != definition.goTypes:
			return frame.ErrContractMismatch
		}
	}
	maps.Copy(r, pending)
	return nil
}

func (h *hostState) Register(declarations ...Declaration) error {
	definitions := make([]*declaration, 0, len(declarations))
	for _, token := range declarations {
		if lo.IsNil(token) {
			return frame.ErrInvalid
		}
		definition := token.definition()
		if definition == nil {
			return frame.ErrInvalid
		}
		definitions = append(definitions, definition)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.lifetime.IsClosing() {
		return frame.ErrClosed
	}
	return h.contracts.admit(definitions...)
}

func (r contractRegistry) exportDefinition(export ExportValue) *declaration {
	definition := r.lookup(export.Contract)
	service, ok := export.Value.(frame.Service)
	if !ok || definition == nil {
		return definition
	}
	if !service.Valid() {
		return nil
	}
	if export.Contract.Mode == PortableMode {
		callable := r.valueDefinition(export.Contract)
		if callable == nil || !service.Implements(callable.capability) {
			return nil
		}
	}
	return definition
}

func (r contractRegistry) valueDefinition(ref ContractRef) *declaration {
	definition := r.lookup(ref)
	if definition != nil && ref.Kind == PointKind {
		definition = r.lookup(definition.valueContract)
	}
	if definition == nil || definition.ref.Kind != ServiceKind {
		return nil
	}
	return definition
}

// ValueContract identifies the callable contract behind a reference: a service
// is its own value contract, a portable Point names its member contract.
func (h *hostState) ValueContract(ref ContractRef) (ContractRef, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	definition := h.contracts.valueDefinition(ref)
	if definition == nil {
		return ContractRef{}, frame.ErrContractMismatch
	}
	return definition.ref, nil
}

// The returned handle cannot replace the admitted model retained by this Host.
func (h *hostState) Capability(ref ContractRef) (frame.Capability, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	definition := h.contracts.valueDefinition(ref)
	if definition == nil || !definition.capability.Valid() {
		return frame.Capability{}, frame.ErrContractMismatch
	}
	return definition.capability, nil
}

func (h *hostState) PrepareMetadata(contract ContractRef, data []byte) (PreparedMetadata, error) {
	value, err := framevalue.ParseJSON(data)
	if err != nil {
		return PreparedMetadata{}, err
	}
	h.mu.Lock()
	definition := h.contracts.lookup(contract)
	h.mu.Unlock()
	if definition == nil {
		return PreparedMetadata{}, frame.ErrContractMismatch
	}
	if err := definition.validateMetadata(value); err != nil {
		return PreparedMetadata{}, err
	}
	return PreparedMetadata{contract: contract, projectionType: definition.goTypes.metadata, value: value}, nil
}
