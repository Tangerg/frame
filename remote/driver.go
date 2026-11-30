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

	"github.com/Tangerg/frame"
	"github.com/Tangerg/frame/distribution"
	framehost "github.com/Tangerg/frame/host"
	"github.com/Tangerg/frame/process"
	"github.com/Tangerg/frame/value"
)

const Profile framehost.Profile = "remote-tls"

// ErrEndpointUnavailable identifies a failed TCP connection before any
// authentication or Frame request crossed the boundary.
var ErrEndpointUnavailable = errors.New("remote: endpoint unavailable")

type Target struct {
	Unit    framehost.UnitRef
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
	targets        map[framehost.UnitRef]endpoint
}

func New(config Config) (*Driver, error) {
	if err := process.ValidateFrameLimit(config.MaxFrameBytes); err != nil {
		return nil, err
	}
	if config.PrepareTimeout <= 0 {
		return nil, fmt.Errorf("%w: remote preparation requires a timeout", frame.ErrInvalid)
	}
	driver := &Driver{maxFrame: config.MaxFrameBytes, prepareTimeout: config.PrepareTimeout}
	if err := driver.SetTargets(config.Targets); err != nil {
		return nil, err
	}
	return driver, nil
}

func (*Driver) Profile() framehost.Profile { return Profile }

// SetTargets publishes one complete configuration for future admissions.
// Each accepted preparation retains its captured endpoint and credentials.
func (d *Driver) SetTargets(targets []Target) error {
	configured := make(map[framehost.UnitRef]endpoint, len(targets))
	for _, target := range targets {
		if err := target.Unit.Validate(); err != nil {
			return err
		}
		if _, exists := configured[target.Unit]; exists {
			return fmt.Errorf("%w: duplicate remote target %q/%q at %s", frame.ErrInvalid, target.Unit.InstallationID, target.Unit.UnitID, target.Unit.Release)
		}
		if _, _, err := net.SplitHostPort(target.Address); err != nil {
			return fmt.Errorf("%w: remote address: %w", frame.ErrInvalid, err)
		}
		configTLS, err := target.TLS.capture()
		if err != nil {
			return err
		}
		configured[target.Unit] = endpoint{address: target.Address, tls: configTLS}
	}
	d.mu.Lock()
	d.targets = configured
	d.mu.Unlock()
	return nil
}

func (d *Driver) endpoint(ref framehost.UnitRef) (endpoint, error) {
	d.mu.RLock()
	target, found := d.targets[ref]
	d.mu.RUnlock()
	if !found {
		return endpoint{}, fmt.Errorf("%w: unconfigured remote target %q/%q at %s", framehost.ErrUnavailable, ref.InstallationID, ref.UnitID, ref.Release)
	}
	return target, nil
}

func (d *Driver) ValidateArchiveUnit(ref framehost.UnitRef, unit distribution.Unit) error {
	if unit.Profile != Profile || unit.ID != ref.UnitID || unit.Module != nil || len(unit.Variants) != 0 || len(unit.Resources) != 0 {
		return fmt.Errorf("%w: remote archive requires a declaration-only unit", distribution.ErrInvalid)
	}
	if err := unit.Declaration().RequirePortable(); err != nil {
		return err
	}
	_, err := d.endpoint(ref)
	return err
}

func (d *Driver) Prepare(ctx context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
	if d == nil || value.IsNil(ctx) || !setup.Valid() {
		return nil, frame.ErrInvalid
	}
	if setup.Unit().Profile != Profile {
		return nil, frame.ErrContractMismatch
	}
	target, err := d.endpoint(setup.Binding().Source)
	if err != nil {
		return nil, err
	}
	preparing, stop := context.WithTimeout(ctx, d.prepareTimeout)
	defer stop()
	return process.Connect(preparing, setup, d.maxFrame, func(ctx context.Context) (io.ReadWriteCloser, error) {
		var dialer net.Dialer
		conn, err := dialer.DialContext(ctx, "tcp", target.address)
		if err != nil {
			if canceled := frame.ContextError(ctx); canceled != nil {
				return nil, errors.Join(canceled, err)
			}
			return nil, fmt.Errorf("%w: %w", ErrEndpointUnavailable, err)
		}
		secured := channel{tls.Client(conn, target.tls)}
		if err := secured.HandshakeContext(ctx); err != nil {
			return nil, errors.Join(fmt.Errorf("remote: authenticate server: %w", err), secured.Close())
		}
		return secured, nil
	})
}
