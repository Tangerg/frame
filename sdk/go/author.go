package frame

import (
	"context"
	"fmt"
	"reflect"
)

type RequiredSlot[T any] struct {
	name     string
	contract Contract[T]
}

type OptionalSlot[T any] struct{ slot RequiredSlot[T] }

func Required[T any](name string, contract Contract[T]) RequiredSlot[T] {
	return RequiredSlot[T]{name: name, contract: contract}
}

func Optional[T any](name string, contract Contract[T]) OptionalSlot[T] {
	return OptionalSlot[T]{slot: Required(name, contract)}
}

func (s RequiredSlot[T]) Declaration() ImportDeclaration {
	return ImportDeclaration{Slot: s.name, Contract: s.contract.Ref()}
}

func (s OptionalSlot[T]) Declaration() ImportDeclaration {
	d := s.slot.Declaration()
	d.Optional = true
	return d
}

func (s RequiredSlot[T]) Get(setup Setup) (T, error) {
	value, _, err := readImport[T](setup, s.Declaration().ImportRequirement)
	return value, err
}

func (s OptionalSlot[T]) Get(setup Setup) (T, bool, error) {
	return readImport[T](setup, s.Declaration().ImportRequirement)
}

func readImport[T any](setup Setup, expected ImportRequirement) (value T, found bool, err error) {
	if setup == nil {
		return value, false, fmt.Errorf("%w: the Setup is nil", ErrInvalid)
	}
	imported, found, err := setup.Import(expected)
	if err != nil || !found {
		return value, false, err
	}
	value, ok := imported.(T)
	if !ok {
		return value, false, fmt.Errorf("%w: the provider of import %s is a %T, not a %s", ErrContractMismatch, expected.Slot, imported, reflect.TypeFor[T]())
	}
	return value, true, nil
}

type ServiceExport[T any] struct {
	name     string
	contract Contract[T]
}

type PointExport[M, V any] struct {
	name  string
	point Point[M, V]
}

func Export[T any](name string, contract Contract[T]) ServiceExport[T] {
	return ServiceExport[T]{name, contract}
}

func Offer[M, V any](name string, point Point[M, V]) PointExport[M, V] {
	return PointExport[M, V]{name, point}
}

func (s ServiceExport[T]) Declaration() ExportDeclaration {
	return ExportDeclaration{Name: s.name, Contract: s.contract.Ref()}
}

func (s PointExport[M, V]) Declaration() ExportDeclaration {
	return ExportDeclaration{Name: s.name, Contract: s.point.Ref()}
}

func (s ServiceExport[T]) Value(implementation T) ExportValue {
	return ExportValue{ExportDeclaration: s.Declaration(), Value: implementation}
}

func (s PointExport[M, V]) Value(metadata M, implementation V) ExportValue {
	return ExportValue{ExportDeclaration: s.Declaration(), Metadata: metadata, Value: implementation}
}

// AcquireResource reserves release capacity before it opens the resource. A
// failed open owns its own rollback.
func AcquireResource[T any](setup Setup, name string, open func(context.Context) (T, error), closeResource func(T) error) (T, ResourceHandle, error) {
	var value T
	if setup == nil || open == nil || closeResource == nil {
		return value, ResourceHandle{}, fmt.Errorf("%w: resource %s needs a setup, and functions to open and close it", ErrInvalid, name)
	}
	work, err := setup.Lifetime().Enter(setup.Context())
	if err != nil {
		return value, ResourceHandle{}, err
	}
	defer work.Finish()
	opened := false
	handle, err := work.Cleanup(name, func() error {
		if !opened {
			return nil
		}
		return closeResource(value)
	})
	if err != nil {
		return value, ResourceHandle{}, err
	}
	value, err = open(work.Context())
	if err != nil {
		_ = handle.ConfirmReleased(nil)
		var zero T
		return zero, ResourceHandle{}, err
	}
	opened = true
	return value, handle, nil
}
