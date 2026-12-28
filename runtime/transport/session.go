package transport

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"

	"github.com/Tangerg/frame/internal/duplex"
	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/sdk/go"
	"github.com/Tangerg/frame/sdk/go/wire"
)

// ErrHandshake means that the opening exchange failed, so the unit was never
// asked to prepare.
var ErrHandshake = errors.New("transport: handshake failed")

// Stdio is the Frame protocol. A managed driver uses it by default.
type Stdio struct{}

var spec = wire.Current()

func (Stdio) Profile() frame.Profile { return frame.LocalProcess }

type wireConnection struct {
	setup      framehost.Setup
	session    *duplex.Callbacks
	handshake  duplex.Handshake
	values     []frame.ExportValue
	negotiated bool
}

func (Stdio) Prepare(setup framehost.Setup, metadata ExportMetadata, maxFrameBytes int) (Connection, error) {
	connection, err := prepareConnection(setup, metadata, maxFrameBytes)
	if err != nil {
		return nil, err
	}
	return connection, nil
}

func prepareConnection(setup framehost.Setup, metadata ExportMetadata, maxFrameBytes int) (*wireConnection, error) {
	if !setup.Valid() {
		return nil, fmt.Errorf("%w: the Setup is empty", frame.ErrInvalid)
	}
	if err := wire.ValidateFrameLimit(maxFrameBytes); err != nil {
		return nil, err
	}
	unit := setup.Unit()
	if err := unit.RequirePortable(); err != nil {
		return nil, err
	}
	s := &duplex.Callbacks{Lifetime: setup.Lifetime(), Services: map[string]frame.Service{}}
	s.Peer = duplex.NewPeer(maxFrameBytes, s.Dispatch, setup.Log().With("installation", setup.Binding().Source.InstallationID, "unit", unit.ID))
	connection := &wireConnection{setup: setup, session: s, handshake: duplex.NewHandshake(unit.ID, maxFrameBytes), values: make([]frame.ExportValue, 0, len(unit.Exports))}
	for _, export := range unit.Exports {
		contract, err := setup.Capability(export.Contract)
		if err != nil {
			return nil, err
		}
		connection.handshake.Export(export.Name, contract)
		service, err := duplex.RemoteService(s.Peer, export.Name, contract, &s.Chunks)
		if err != nil {
			return nil, err
		}
		connection.values = append(connection.values, metadata.Export(export, service))
	}
	for _, slot := range unit.Imports {
		if err := connection.offer(slot); err != nil {
			return nil, err
		}
	}
	if err := setup.OnActivate(connection.activate); err != nil {
		return nil, err
	}
	return connection, nil
}

func (c *wireConnection) offer(slot frame.ImportDeclaration) error {
	s := c.session
	contract, err := c.setup.Capability(slot.Contract)
	if err != nil {
		return err
	}
	resolved, err := c.setup.Imports(slot.Slot)
	if err != nil {
		return err
	}
	c.handshake.Import(slot.Slot, contract, len(resolved))
	var member *frame.ContractRef
	if len(resolved) > 0 && slot.Contract.Kind == frame.PointKind {
		value, err := c.setup.ValueContract(slot.Contract)
		if err != nil {
			return err
		}
		member = &value
	}
	for _, provider := range resolved {
		svc, ok := provider.Value.(frame.Service)
		if provider.Local {
			svc, err = duplex.RemoteService(s.Peer, provider.Source.Export, contract, &s.Chunks)
			if err != nil {
				return err
			}
		} else if !ok || !svc.Implements(contract) {
			return fmt.Errorf("%w: the import %s needs a portable service, and %s does not provide one", frame.ErrContractMismatch, slot.Slot, provider.Source)
		}
		handle := rand.Text()
		s.Services[handle] = svc
		c.handshake.Grant(slot.Slot, handle, provider.Source, member)
	}
	return nil
}

func (c *wireConnection) Connect(ctx context.Context, ch io.ReadWriteCloser) ([]frame.ExportValue, error) {
	s := c.session
	if err := s.Peer.Attach(ch); err != nil {
		return nil, err
	}
	if err := c.setup.ValidateCurrent(ctx); err != nil {
		return nil, err
	}
	if err := c.handshake.Negotiate(ctx, s.Peer); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrHandshake, err)
	}
	c.negotiated = true
	if err := c.setup.ValidateCurrent(ctx); err != nil {
		return nil, err
	}
	if err := c.handshake.Prepare(ctx, s.Peer); err != nil {
		return nil, err
	}
	context.AfterFunc(s.Peer.Context(), func() {
		s.Lifetime.Cancel(context.Cause(s.Peer.Context()))
	})
	return c.values, nil
}

func (c *wireConnection) activate(ctx context.Context) error {
	s := c.session
	s.Enabled.Store(true)
	err := s.Peer.Acknowledge(ctx, spec.Methods.Activate, struct{}{})
	if err != nil {
		s.Enabled.Store(false)
	}
	return err
}

func (c *wireConnection) Close(ctx context.Context) error {
	s := c.session
	s.Enabled.Store(false)
	var err error
	if c.negotiated && s.Peer.Context().Err() == nil {
		err = s.Peer.Acknowledge(ctx, spec.Methods.Close, struct{}{})
	}
	return errors.Join(err, s.Peer.Shutdown(io.EOF))
}
