package host

import (
	"bytes"
	"context"
	"fmt"
	"slices"
	"sync"

	"github.com/Tangerg/frame/sdk/go"
)

// Driver materializes one approved unit. Its exports and resources remain
// owned by Setup's instance; it cannot choose replacements for imports.
type Driver interface {
	Profile() frame.Profile
	Prepare(context.Context, Setup) ([]frame.ExportValue, error)
}

// ExportValidator admits a driver's host-side representation when its execution
// realm cannot expose the contract's local Go implementation. The driver must
// validate the value against the original instance and export identity.
type ExportValidator interface {
	ValidateExport(instanceID string, export frame.ExportValue) error
}

// RealmDriver creates separate actual instances for each explicitly addressed
// execution realm. Provider selection remains with Host.
type RealmDriver interface {
	Driver
	RealmBound() bool
}

type registeredDriver struct {
	Driver
	realmBound bool
}

// OrderExports checks a complete preparation against an admitted unit before
// any driver validator or metadata codec runs. It detaches the returned slice
// because those callbacks can reenter the driver. Declared exports come first
// in declaration order, then additional Point members in preparation order.
func OrderExports(declared []frame.ExportDeclaration, actual []frame.ExportValue) ([]frame.ExportValue, error) {
	byName := make(map[string]int, len(actual))
	for i, export := range actual {
		if err := export.Validate(); err != nil {
			return nil, err
		}
		if _, found := byName[export.Name]; found {
			return nil, fmt.Errorf("%w: duplicate actual export %s", frame.ErrInvalid, export.Name)
		}
		byName[export.Name] = i
	}
	ordered := make([]frame.ExportValue, 0, len(actual))
	for _, expected := range declared {
		i, found := byName[expected.Name]
		if !found || actual[i].Contract != expected.Contract {
			return nil, fmt.Errorf("%w: missing exact export %s", frame.ErrContractMismatch, expected.Name)
		}
		ordered = append(ordered, actual[i])
		delete(byName, expected.Name)
	}
	if len(byName) == 0 {
		return ordered, nil
	}
	for _, export := range actual {
		if _, additional := byName[export.Name]; !additional {
			continue
		}
		if !frame.DeclaresPoint(declared, export.Contract) {
			return nil, fmt.Errorf("%w: undeclared export %s", frame.ErrContractMismatch, export.Name)
		}
		ordered = append(ordered, export)
	}
	return ordered, nil
}

// Setup is one preparation of a unitInstance. It ends when the preparation
// returns; an activation callback registered during it runs after admission.
type Setup struct{ *setupCall }

// Copies share activation registration until the original preparation returns.
type setupCall struct {
	host     *hostState
	instance *unitInstance
	work     frame.Work
	imports  map[string][]frame.BoundValue

	mu       sync.Mutex
	sealed   bool
	activate func(context.Context) error
}

func (s Setup) Unit() frame.UnitDeclaration { return s.instance.unit.Clone() }
func (s Setup) Binding() UnitBinding        { return s.instance.binding.Clone() }
func (s Setup) Snapshot() BindingSnapshot   { return s.instance.snapshot.Clone() }
func (s Setup) Configuration() []byte       { return bytes.Clone(s.instance.configuration) }
func (s Setup) InstanceID() string          { return s.instance.id }
func (s Setup) Generation() uint64          { return s.instance.generation }
func (s Setup) Epoch() uint64               { return s.host.Epoch() }
func (s Setup) ScopeGrant() ScopeGrant      { return s.instance.grant() }
func (s Setup) Realm() RealmID              { return s.instance.realm }

// Valid reports whether the handle names a preparation; the zero Setup does not.
func (s Setup) Valid() bool { return s.setupCall != nil }

func (s Setup) Lifetime() frame.Lifetime {
	if s.setupCall == nil {
		return frame.Lifetime{}
	}
	return s.instance.lifetime
}

func (s Setup) Context() context.Context {
	if s.setupCall == nil {
		return nil
	}
	return s.work.Context()
}

func (s Setup) ValueContract(ref frame.ContractRef) (frame.ContractRef, error) {
	return s.host.ValueContract(ref)
}

func (s Setup) Capability(ref frame.ContractRef) (frame.Capability, error) {
	return s.host.Capability(ref)
}

func (s Setup) Own(resource frame.Resource, dependencies ...frame.ResourceHandle) (frame.ResourceHandle, error) {
	if s.setupCall == nil {
		return frame.ResourceHandle{}, frame.ErrInvalid
	}
	return s.work.Own(resource, dependencies...)
}
func (s Setup) Cleanup(name string, closeResource func() error, dependencies ...frame.ResourceHandle) (frame.ResourceHandle, error) {
	if s.setupCall == nil {
		return frame.ResourceHandle{}, frame.ErrInvalid
	}
	return s.work.Cleanup(name, closeResource, dependencies...)
}

func (h *hostState) OwnsSetup(s Setup) bool {
	return h != nil && s.setupCall != nil && s.host == h
}

// ValidateCurrent checks the original instance and frozen binding together,
// before a driver exposes a previously prepared execution to its realm.
func (s Setup) ValidateCurrent(ctx context.Context) error {
	if s.setupCall == nil {
		return frame.ErrInvalid
	}
	return s.instance.validateCurrent(ctx)
}

func (s Setup) OnActivate(activate func(context.Context) error) error {
	if s.setupCall == nil || activate == nil {
		return frame.ErrInvalid
	}
	call := s.setupCall
	call.host.mu.Lock()
	defer call.host.mu.Unlock()
	call.mu.Lock()
	defer call.mu.Unlock()
	if call.sealed || !call.instance.isCurrentLocked() {
		return frame.ErrClosed
	}
	if call.activate != nil {
		return frame.ErrInvalid
	}
	call.activate = activate
	return nil
}

func (c *setupCall) finishActivationRegistration() func(context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sealed = true
	activate := c.activate
	c.activate = nil
	return activate
}

func (s Setup) Imports(slot string) ([]frame.BoundValue, error) {
	if s.setupCall == nil {
		return nil, frame.ErrInvalid
	}
	values, found := s.imports[slot]
	if !found {
		return nil, fmt.Errorf("%w: undeclared import slot %s", frame.ErrInvalid, slot)
	}
	return slices.Clone(values), nil
}

func (s Setup) Import(expected frame.ImportRequirement) (any, bool, error) {
	if s.setupCall == nil || expected.Contract == (frame.ContractRef{}) {
		return nil, false, frame.ErrInvalid
	}
	declared, exists := s.instance.unit.ImportSlot(expected.Slot)
	if !exists {
		return nil, false, fmt.Errorf("%w: undeclared import slot %q", frame.ErrInvalid, expected.Slot)
	}
	if declared.ImportRequirement != expected {
		return nil, false, frame.ErrContractMismatch
	}
	values := s.imports[expected.Slot]
	switch {
	case len(values) == 0 && expected.Optional:
		return nil, false, nil
	case len(values) == 0:
		return nil, false, ErrUnavailable
	case len(values) != 1 || values[0].Source.Contract != declared.Contract:
		return nil, false, frame.ErrContractMismatch
	case values[0].Local:
		return nil, false, ErrUnavailable
	}
	return values[0].Value, true, nil
}
