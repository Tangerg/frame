package distribution

import (
	"context"
	"errors"
	"fmt"

	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/sdk/go"
)

// ArchiveDriver checks an archive unit before it is installed. A Driver has to
// implement it if this package does not know its profile.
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

// Install needs a Lease from an import, because Trust judges the original
// source again. The Host must share the Store's Admission. The Lease may be
// closed while Install runs.
func (l Lease) Install(ctx context.Context, host framehost.Host, config Installation) (record framehost.InstallationRecord, err error) {
	if err := config.ID.Validate(); err != nil {
		return record, err
	}
	pin, err := l.share()
	if err != nil {
		return record, err
	}
	defer func() { err = errors.Join(err, pin.Close()) }()
	store, source := pin.claim.store, pin.claim.source
	if !host.Valid() || host.Admission() != store.admission {
		return record, fmt.Errorf("%w: the Host does not share the Admission of the Store", frame.ErrInvalid)
	}
	if source == nil {
		return record, fmt.Errorf("%w: a Lease from Acquire has no source to judge; import the release again", ErrUntrusted)
	}
	release := pin.Snapshot()
	definition := frame.Definition{Revision: release.Digest}
	reference := frame.ReleaseRef{InstallationID: config.ID, Release: release.Digest}
	for _, entry := range release.Manifest.Units {
		unit, e := entry.executableUnit(host, reference, config.Native)
		if e != nil {
			return record, fmt.Errorf("unit %s: %w", entry.ID, e)
		}
		definition.Units = append(definition.Units, unit)
	}
	plugin, err := frame.Define(definition)
	if err != nil {
		return record, err
	}
	if err := store.checkTrust(ctx, *source, release); err != nil {
		return record, err
	}
	return host.Install(ctx, framehost.InstallationConfig{ID: config.ID, Plugin: plugin, Configuration: config.Configuration, Enabled: config.Enabled})
}

func (u Unit) executableUnit(host framehost.Host, reference frame.ReleaseRef, native func(frame.UnitID) (frame.SetupFunc, error)) (frame.Unit, error) {
	unit := frame.Unit{Declaration: u.Declaration()}
	if u.Profile == frame.NativeGo {
		if native == nil {
			return frame.Unit{}, fmt.Errorf("%w: the application must supply its code through Installation.Native", framehost.ErrUnavailable)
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
		return frame.Unit{}, fmt.Errorf("%w: the Host has no driver for the profile %s", framehost.ErrUnavailable, u.Profile)
	}
	if validator, ok := driver.(ArchiveDriver); ok {
		return unit, validator.ValidateArchiveUnit(reference, u.snapshot())
	}
	standard, err := u.profileShape()
	if !standard {
		return frame.Unit{}, fmt.Errorf("%w: the driver of the profile %s does not implement ArchiveDriver", framehost.ErrUnavailable, u.Profile)
	}
	return unit, err
}
