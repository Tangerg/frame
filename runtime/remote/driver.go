// Package remote connects units to servers that already run, over mutual TLS.
package remote

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"time"

	"github.com/Tangerg/frame/internal/mtls"
	"github.com/Tangerg/frame/runtime/distribution"
	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/runtime/transport"
	"github.com/Tangerg/frame/sdk/go"
	"github.com/Tangerg/frame/sdk/go/wire"
)

const Profile frame.Profile = "remote-tls"

// ErrEndpointUnavailable means that no TCP connection was established, so
// nothing was authenticated or sent.
var ErrEndpointUnavailable = errors.New("remote: endpoint unavailable")

type Target struct {
	Unit    frame.UnitRef
	Address string
	TLS     ClientTLS
}

type Config struct {
	Targets        []Target
	MaxFrameBytes  int
	PrepareTimeout time.Duration
}

type endpoint struct {
	address string
	tls     *tls.Config
}

type Driver struct {
	maxFrame       int
	prepareTimeout time.Duration
	mu             sync.RWMutex
	targets        map[frame.UnitRef]endpoint
}

func New(config Config) (*Driver, error) {
	if err := wire.ValidateFrameLimit(config.MaxFrameBytes); err != nil {
		return nil, err
	}
	if config.PrepareTimeout <= 0 {
		return nil, fmt.Errorf("%w: PrepareTimeout is %s; use a positive value", frame.ErrInvalid, config.PrepareTimeout)
	}
	driver := &Driver{maxFrame: config.MaxFrameBytes, prepareTimeout: config.PrepareTimeout}
	if err := driver.SetTargets(config.Targets); err != nil {
		return nil, err
	}
	return driver, nil
}

func (*Driver) Profile() frame.Profile { return Profile }

// SetTargets replaces every target. A preparation that has started keeps the
// endpoint it began with.
func (d *Driver) SetTargets(targets []Target) error {
	configured := make(map[frame.UnitRef]endpoint, len(targets))
	for _, target := range targets {
		if err := target.Unit.Validate(); err != nil {
			return err
		}
		if _, exists := configured[target.Unit]; exists {
			return fmt.Errorf("%w: the unit %s has two targets", frame.ErrInvalid, target.Unit)
		}
		if _, _, err := net.SplitHostPort(target.Address); err != nil {
			return fmt.Errorf("%w: the target of the unit %s: %w", frame.ErrInvalid, target.Unit, err)
		}
		configTLS, err := target.TLS.capture()
		if err != nil {
			return fmt.Errorf("the target of the unit %s: %w", target.Unit, err)
		}
		configured[target.Unit] = endpoint{address: target.Address, tls: configTLS}
	}
	d.mu.Lock()
	d.targets = configured
	d.mu.Unlock()
	return nil
}

func (d *Driver) endpoint(ref frame.UnitRef) (endpoint, error) {
	d.mu.RLock()
	target, found := d.targets[ref]
	d.mu.RUnlock()
	if !found {
		return endpoint{}, fmt.Errorf("%w: the unit %s of the release %s has no target", framehost.ErrUnavailable, ref, ref.Release)
	}
	return target, nil
}

var _ distribution.ArchiveDriver = (*Driver)(nil)

func (d *Driver) ValidateArchiveUnit(release frame.ReleaseRef, unit distribution.Unit) error {
	if unit.Module != nil || len(unit.Variants) != 0 || len(unit.Resources) != 0 {
		return fmt.Errorf("%w: the unit %s runs on a server, so the archive cannot have a module, variants or resources for it", frame.ErrInvalid, unit.ID)
	}
	if err := unit.Declaration().RequirePortable(); err != nil {
		return err
	}
	_, err := d.endpoint(frame.UnitRef{ReleaseRef: release, UnitID: unit.ID})
	return err
}

func (d *Driver) Prepare(ctx context.Context, setup framehost.Setup) ([]frame.ExportValue, error) {
	target, err := d.endpoint(setup.Binding().Source)
	if err != nil {
		return nil, err
	}
	preparing, stop := context.WithTimeout(ctx, d.prepareTimeout)
	defer stop()
	return transport.Connect(preparing, setup, d.maxFrame, func(ctx context.Context) (io.ReadWriteCloser, error) {
		var dialer net.Dialer
		conn, err := dialer.DialContext(ctx, "tcp", target.address)
		if err != nil {
			if canceled := frame.ContextError(ctx); canceled != nil {
				return nil, fmt.Errorf("%w: %w", canceled, err)
			}
			return nil, fmt.Errorf("%w: %w", ErrEndpointUnavailable, err)
		}
		secured := mtls.Channel{Conn: tls.Client(conn, target.tls)}
		if err := secured.HandshakeContext(ctx); err != nil {
			return nil, errors.Join(fmt.Errorf("remote: the TLS handshake with %s: %w", target.address, err), secured.Close())
		}
		return secured, nil
	})
}
