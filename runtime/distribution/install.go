package distribution

import (
	"context"
	"errors"
	"fmt"

	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/sdk/go"
)

// Archive integrity cannot prove runtime support; each execution adapter
// must admit its own entry shape before the Host installs it.
type ArchiveDriver interface {
	framehost.Driver
	ValidateArchiveUnit(frame.ReleaseRef, Unit) error
}

type Installation struct {
	ID            frame.InstallationID
	Enabled       bool
	Configuration []byte
	Native        func(frame.UnitID) (frame.SetupFunc, error)
}

// Slow profile validation cannot relinquish content before the Host accepts
// or rejects the original release.
func (l Lease) Install(ctx context.Context, host framehost.Host, config Installation) (record framehost.InstallationRecord, err error) {
	if l.claim == nil || !host.Valid() {
		return record, frame.ErrInvalid
	}
	if err := config.ID.Validate(); err != nil {
		return record, err
	}
	claim := l.claim
	claim.mu.Lock()
	store := claim.store
	digest := claim.release.Digest
	source := claim.source
	claim.mu.Unlock()
	if store == nil {
		return record, frame.ErrClosed
	}
	if host.Admission() != store.admission {
		return record, frame.ErrInvalid
	}
	if source == nil {
		return record, fmt.Errorf("%w: installation requires original import provenance", ErrUntrusted)
	}
	pin, err := store.Acquire(ctx, digest)
	if err != nil {
		return record, err
	}
	defer func() { err = errors.Join(err, pin.Close()) }()
	release := pin.Snapshot()
	definition := frame.Definition{Revision: digest}
	reference := frame.ReleaseRef{InstallationID: config.ID, Release: digest}
	for _, entry := range release.Manifest.Units {
		unit, e := entry.executableUnit(host, reference, config.Native)
		if e != nil {
			return record, fmt.Errorf("distribution: unit %q: %w", entry.ID, e)
		}
		definition.Units = append(definition.Units, unit)
	}
	plugin, err := frame.Define(definition)
	if err != nil {
		return record, err
	}
	if err := store.checkTrust(ctx, *source, release); err != nil {
		return record, errors.Join(ErrUntrusted, err)
	}
	return host.Install(ctx, framehost.InstallationConfig{ID: config.ID, Plugin: plugin, Configuration: config.Configuration, Enabled: config.Enabled})
}

func (u Unit) executableUnit(host framehost.Host, reference frame.ReleaseRef, native func(frame.UnitID) (frame.SetupFunc, error)) (frame.Unit, error) {
	unit := frame.Unit{Declaration: u.Declaration()}
	if u.Profile == frame.NativeGo {
		if native == nil {
			return frame.Unit{}, framehost.ErrUnavailable
		}
		fn, err := native(u.ID)
		if err != nil {
			return frame.Unit{}, err
		}
		unit.Setup = fn
		return unit, nil
	}
	driver, ok := host.Driver(u.Profile)
	if !ok {
		return frame.Unit{}, fmt.Errorf("%w: unsupported profile %s", framehost.ErrUnavailable, u.Profile)
	}
	if validator, ok := driver.(ArchiveDriver); ok {
		return unit, validator.ValidateArchiveUnit(reference, u.snapshot())
	}
	standard, err := u.profileShape()
	if !standard {
		return frame.Unit{}, fmt.Errorf("%w: profile %s lacks an archive validator", framehost.ErrUnavailable, u.Profile)
	}
	return unit, err
}
