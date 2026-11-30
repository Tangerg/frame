package distribution

import (
	"context"
	"errors"
	"fmt"

	"github.com/Tangerg/frame"
	framehost "github.com/Tangerg/frame/host"
)

// Archive integrity cannot prove runtime support; each execution adapter
// must admit its own entry shape before the Host installs it.
type ArchiveDriver interface {
	framehost.Driver
	ValidateArchiveUnit(framehost.UnitRef, Unit) error
}

type Installation struct {
	ID            framehost.InstallationID
	Enabled       bool
	Configuration []byte
	Native        func(framehost.UnitID) (framehost.SetupFunc, error)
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
	definition := framehost.Definition{Revision: digest}
	reference := framehost.ReleaseRef{InstallationID: config.ID, Release: digest}
	for _, entry := range release.Manifest.Units {
		unit, e := entry.executableUnit(host, reference, config.Native)
		if e != nil {
			return record, fmt.Errorf("distribution: unit %q: %w", entry.ID, e)
		}
		definition.Units = append(definition.Units, unit)
	}
	plugin, err := framehost.Define(definition)
	if err != nil {
		return record, err
	}
	if err := store.checkTrust(ctx, *source, release); err != nil {
		return record, errors.Join(ErrUntrusted, err)
	}
	return host.Install(ctx, framehost.InstallationConfig{ID: config.ID, Plugin: plugin, Configuration: config.Configuration, Enabled: config.Enabled})
}

func (u Unit) executableUnit(host framehost.Host, reference framehost.ReleaseRef, native func(framehost.UnitID) (framehost.SetupFunc, error)) (framehost.Unit, error) {
	unit := framehost.Unit{Declaration: u.Declaration()}
	if u.Profile == framehost.NativeGo {
		if native == nil {
			return framehost.Unit{}, framehost.ErrUnavailable
		}
		fn, err := native(u.ID)
		if err != nil {
			return framehost.Unit{}, err
		}
		unit.Setup = fn
		return unit, nil
	}
	driver, ok := host.Driver(u.Profile)
	if !ok {
		return framehost.Unit{}, fmt.Errorf("%w: unsupported profile %s", framehost.ErrUnavailable, u.Profile)
	}
	if validator, ok := driver.(ArchiveDriver); ok {
		return unit, validator.ValidateArchiveUnit(framehost.UnitRef{ReleaseRef: reference, UnitID: u.ID}, u.snapshot())
	}
	standard, err := u.profileShape()
	if !standard {
		return framehost.Unit{}, fmt.Errorf("%w: profile %s lacks an archive validator", framehost.ErrUnavailable, u.Profile)
	}
	return unit, err
}
