package remote

import (
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"time"

	"github.com/Tangerg/frame"
	framehost "github.com/Tangerg/frame/host"
	"github.com/Tangerg/frame/process"
	"github.com/Tangerg/frame/value"
)

const Profile framehost.Profile = "remote-tls"

// Config connects one exact installed release to one authenticated endpoint.
// Host alone supplies its scope, imports and exports; no discovery or fallback
// target is consulted after admission.
type Config struct {
	Target         framehost.UnitRef
	Address        string
	TLS            ClientTLS
	MaxFrameBytes  int
	PrepareTimeout time.Duration
}

type Driver struct {
	target         framehost.UnitRef
	address        string
	tls            *tls.Config
	maxFrame       int
	prepareTimeout time.Duration
}

func New(config Config) (*Driver, error) {
	if err := config.Target.Validate(); err != nil {
		return nil, err
	}
	if _, _, err := net.SplitHostPort(config.Address); err != nil {
		return nil, fmt.Errorf("%w: remote address: %w", frame.ErrInvalid, err)
	}
	if err := process.ValidateFrameLimit(config.MaxFrameBytes); err != nil {
		return nil, err
	}
	if config.PrepareTimeout <= 0 {
		return nil, fmt.Errorf("%w: remote preparation requires a timeout", frame.ErrInvalid)
	}
	configTLS, err := config.TLS.capture()
	if err != nil {
		return nil, err
	}
	return &Driver{target: config.Target, address: config.Address, tls: configTLS, maxFrame: config.MaxFrameBytes, prepareTimeout: config.PrepareTimeout}, nil
}

func (*Driver) Profile() framehost.Profile { return Profile }

func (d *Driver) Prepare(ctx context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
	if d == nil || value.IsNil(ctx) || !setup.Valid() {
		return nil, frame.ErrInvalid
	}
	if setup.Unit().Profile != Profile || setup.Binding().Source != d.target {
		return nil, frame.ErrContractMismatch
	}
	preparing, stop := context.WithTimeout(ctx, d.prepareTimeout)
	defer stop()
	dialer := tls.Dialer{Config: d.tls}
	return process.Connect(preparing, setup, d.maxFrame, func(ctx context.Context) (io.ReadWriteCloser, error) {
		conn, err := dialer.DialContext(ctx, "tcp", d.address)
		if err != nil {
			return nil, fmt.Errorf("remote: connect and authenticate: %w", err)
		}
		return channel{conn.(*tls.Conn)}, nil
	})
}
