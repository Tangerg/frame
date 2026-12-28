package host

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"slices"
	"sync"

	"github.com/Tangerg/frame/sdk/go"
)

// Driver prepares one approved unit. It must not choose other providers for the
// unit's imports.
type Driver interface {
	Profile() frame.Profile
	Prepare(context.Context, Setup) ([]frame.ExportValue, error)
}

// ExportValidator is a Driver whose exports stand for values in another realm.
// They do not have the contract's Go type, so the driver checks them itself.
type ExportValidator interface {
	ValidateExport(export frame.ExportValue) error
}

// RealmDriver runs a separate instance of its units in every realm.
type RealmDriver interface {
	Driver
	RealmBound() bool
}

type registeredDriver struct {
	Driver
	realmBound bool
}

// OrderExports checks that actual holds every declared export and that any
// other export is a member of a declared Point. It returns a new slice: the
// declared exports in declaration order, then the others in their original
// order.
func OrderExports(declared []frame.ExportDeclaration, actual []frame.ExportValue) ([]frame.ExportValue, error) {
	byName := make(map[string]int, len(actual))
	for i, export := range actual {
		if err := export.Validate(); err != nil {
			return nil, err
		}
		if _, found := byName[export.Name]; found {
			return nil, fmt.Errorf("%w: the unit returned export %s twice", frame.ErrInvalid, export.Name)
		}
		byName[export.Name] = i
	}
	ordered := make([]frame.ExportValue, 0, len(actual))
	for _, expected := range declared {
		i, found := byName[expected.Name]
		if !found || actual[i].Contract != expected.Contract {
			return nil, fmt.Errorf("%w: the unit did not return export %s with contract %s", frame.ErrContractMismatch, expected.Name, expected.Contract)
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
			return nil, fmt.Errorf("%w: the unit returned export %s, which it does not declare", frame.ErrContractMismatch, export.Name)
		}
		ordered = append(ordered, export)
	}
	return ordered, nil
}

// Setup is one preparation of an instance and ends when Prepare returns. The
// callback given to OnActivate runs after that.
type Setup struct{ *setupCall }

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
func (s Setup) Log() *slog.Logger           { return s.host.log }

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
		return frame.ResourceHandle{}, errNoSetup
	}
	return s.work.Own(resource, dependencies...)
}

func (s Setup) Cleanup(name string, closeResource func() error, dependencies ...frame.ResourceHandle) (frame.ResourceHandle, error) {
	if s.setupCall == nil {
		return frame.ResourceHandle{}, errNoSetup
	}
	return s.work.Cleanup(name, closeResource, dependencies...)
}

func (h *hostState) OwnsSetup(s Setup) bool {
	return h != nil && s.setupCall != nil && s.host == h
}

// ValidateCurrent fails when the instance or its binding may no longer serve.
// Call it before exposing a prepared execution.
func (s Setup) ValidateCurrent(ctx context.Context) error {
	if s.setupCall == nil {
		return errNoSetup
	}
	return s.instance.validateCurrent(ctx)
}

func (s Setup) OnActivate(activate func(context.Context) error) error {
	if s.setupCall == nil {
		return errNoSetup
	}
	if activate == nil {
		return errNoCallback
	}
	call := s.setupCall
	call.host.mu.Lock()
	defer call.host.mu.Unlock()
	call.mu.Lock()
	defer call.mu.Unlock()
	if call.sealed || !call.instance.isCurrentLocked() {
		return fmt.Errorf("%w: the setup of the unit %s", frame.ErrClosed, call.instance.binding.Source)
	}
	if call.activate != nil {
		return fmt.Errorf("%w: OnActivate was already called", frame.ErrInvalid)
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
		return nil, errNoSetup
	}
	values, found := s.imports[slot]
	if !found {
		return nil, fmt.Errorf("%w: the unit declares no import %s", frame.ErrInvalid, slot)
	}
	return slices.Clone(values), nil
}

func (s Setup) Import(expected frame.ImportRequirement) (any, bool, error) {
	if s.setupCall == nil {
		return nil, false, errNoSetup
	}
	if expected.Contract == (frame.ContractRef{}) {
		return nil, false, fmt.Errorf("%w: the contract for the import %s is empty", frame.ErrInvalid, expected.Slot)
	}
	declared, exists := s.instance.unit.ImportSlot(expected.Slot)
	if !exists {
		return nil, false, fmt.Errorf("%w: the unit declares no import %s", frame.ErrInvalid, expected.Slot)
	}
	if declared.ImportRequirement != expected {
		return nil, false, fmt.Errorf("%w: the unit declares import %s differently", frame.ErrContractMismatch, expected.Slot)
	}
	values := s.imports[expected.Slot]
	switch {
	case len(values) == 0 && expected.Optional:
		return nil, false, nil
	case len(values) == 0:
		return nil, false, fmt.Errorf("%w: import %s has no provider", ErrUnavailable, expected.Slot)
	case len(values) != 1 || values[0].Source.Contract != declared.Contract:
		return nil, false, fmt.Errorf("%w: import %s has other providers than one %s", frame.ErrContractMismatch, expected.Slot, declared.Contract)
	case values[0].Local:
		return nil, false, fmt.Errorf("%w: import %s is an export of the unit itself, which has no value during setup", ErrUnavailable, expected.Slot)
	}
	return values[0].Value, true, nil
}
