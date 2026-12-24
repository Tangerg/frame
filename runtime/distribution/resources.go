package distribution

import (
	"context"
	"fmt"
	"slices"

	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

// Resources reads the declared resources of a unit until its instance closes.
type Resources struct {
	lease Lease
	files []string
}

func (r *Resources) Files() []string { return slices.Clone(r.files) }

func (r *Resources) Read(ctx context.Context, path string) ([]byte, error) {
	if !slices.Contains(r.files, path) {
		return nil, fmt.Errorf("%w: the unit has no resource %q", frame.ErrInvalid, path)
	}
	return r.lease.Read(ctx, path)
}

const contentResourceName = "static content"

type ResourceDriver struct{ store *storeAuthority }

func (d ResourceDriver) Valid() bool { return d.store != nil }

func NewResourceDriver(store Store) (ResourceDriver, error) {
	if !store.Valid() {
		return ResourceDriver{}, fmt.Errorf("%w: the Store was not opened", frame.ErrInvalid)
	}
	return ResourceDriver{store: store.storeAuthority}, nil
}

func (ResourceDriver) Profile() frame.Profile { return frame.StaticResource }

func (d ResourceDriver) Prepare(ctx context.Context, setup framehost.Setup) ([]frame.ExportValue, error) {
	lease, _, err := frame.AcquireResource(setup, contentResourceName,
		func(context.Context) (Lease, error) {
			return d.store.Acquire(ctx, setup.Binding().Source.Release)
		},
		func(lease Lease) error { return lease.Close() },
	)
	if err != nil {
		return nil, err
	}
	declaration := setup.Unit()
	manifest := lease.Snapshot().Manifest
	declared, found := manifest.Unit(declaration.ID)
	if !found || declared.Profile != frame.StaticResource || len(declaration.Imports) != 0 || !slices.Equal(declared.Declaration().Exports, declaration.Exports) {
		return nil, fmt.Errorf("%w: unit %s is not the unit in the manifest of its release", frame.ErrContractMismatch, declaration.ID)
	}
	resources := &Resources{lease: lease, files: slices.Clone(declared.Resources)}
	values := make([]frame.ExportValue, 0, len(declaration.Exports))
	for _, export := range declared.Exports {
		var metadata any
		if export.Metadata != (framevalue.JSON{}) {
			metadata = export.Metadata
		}
		values = append(values, frame.ExportValue{ExportDeclaration: export.ExportDeclaration, Metadata: metadata, Value: resources})
	}
	return values, nil
}
