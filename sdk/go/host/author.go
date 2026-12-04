package host

import (
	"context"

	"github.com/Tangerg/frame/sdk/go"
)

// Slots bind an author's language type to the same declaration inspected by the host.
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
func (s RequiredSlot[T]) importDeclaration() ImportDeclaration {
	return ImportDeclaration{Slot: s.name, Contract: s.contract.Ref()}
}
func (s OptionalSlot[T]) importDeclaration() ImportDeclaration {
	d := s.slot.importDeclaration()
	d.Optional = true
	return d
}
func (s RequiredSlot[T]) Get(setup Setup) (T, error) {
	value, _, err := readImport[T](setup, s.importDeclaration())
	return value, err
}
func (s OptionalSlot[T]) Get(setup Setup) (T, bool, error) {
	return readImport[T](setup, s.importDeclaration())
}

type ImportSlot interface{ importDeclaration() ImportDeclaration }
type OutputSlot interface{ exportDeclaration() ExportDeclaration }

func Imports(slots ...ImportSlot) []ImportDeclaration {
	out := make([]ImportDeclaration, len(slots))
	for i, s := range slots {
		out[i] = s.importDeclaration()
	}
	return out
}
func Exports(slots ...OutputSlot) []ExportDeclaration {
	out := make([]ExportDeclaration, len(slots))
	for i, s := range slots {
		out[i] = s.exportDeclaration()
	}
	return out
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
func (s ServiceExport[T]) exportDeclaration() ExportDeclaration {
	return ExportDeclaration{Name: s.name, Contract: s.contract.Ref()}
}
func (s PointExport[M, V]) exportDeclaration() ExportDeclaration {
	return ExportDeclaration{Name: s.name, Contract: s.point.Ref()}
}
func (s ServiceExport[T]) Value(implementation T) ExportValue {
	return ExportValue{Name: s.name, Contract: s.contract.Ref(), Value: implementation}
}

func (s PointExport[M, V]) Value(metadata M, implementation V) ExportValue {
	return ExportValue{Name: s.name, Contract: s.point.Ref(), Metadata: metadata, Value: implementation}
}

// AcquireResource reserves release capacity before opening the resource. The
// opener transfers ownership only on success; on failure it owns its rollback.
func AcquireResource[T any](setup Setup, name string, open func(context.Context) (T, error), closeResource func(T) error) (T, frame.ResourceHandle, error) {
	var value T
	work, err := setup.Lifetime().Enter(setup.Context())
	if err != nil {
		return value, frame.ResourceHandle{}, err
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
		return value, frame.ResourceHandle{}, err
	}
	value, err = open(work.Context())
	if err != nil {
		_ = handle.ConfirmReleased(nil)
		var zero T
		return zero, frame.ResourceHandle{}, err
	}
	opened = true
	return value, handle, nil
}
