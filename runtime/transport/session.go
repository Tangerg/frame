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

// ErrHandshake means the opening exchange failed before the Host could
// send Prepare. It says nothing about process exit or earlier sessions.
var ErrHandshake = errors.New("process: handshake failed")

// Stdio negotiates the Frame protocol on an attached child channel.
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
		return nil, frame.ErrInvalid
	}
	if err := wire.ValidateFrameLimit(maxFrameBytes); err != nil {
		return nil, err
	}
	unit := setup.Unit()
	if err := unit.RequirePortable(); err != nil {
		return nil, err
	}
	s := &duplex.Callbacks{Lifetime: setup.Lifetime(), Services: map[string]frame.Service{}}
	s.Peer = duplex.NewPeer(maxFrameBytes, s.Dispatch)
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

// offer grants the child one handle per provider the Host bound to slot. A
// provider inside the same unit is served back through the child itself.
func (a *wireConnection) offer(slot frame.ImportDeclaration) error {
	s := a.session
	contract, err := a.setup.Capability(slot.Contract)
	if err != nil {
		return err
	}
	resolved, err := a.setup.Imports(slot.Slot)
	if err != nil {
		return err
	}
	a.handshake.Import(slot.Slot, contract, len(resolved))
	var member *frame.ContractRef
	if len(resolved) > 0 && slot.Contract.Kind == frame.PointKind {
		value, err := a.setup.ValueContract(slot.Contract)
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
			return fmt.Errorf("%w: slot %s requires a portable service", frame.ErrContractMismatch, slot.Slot)
		}
		handle := rand.Text()
		s.Services[handle] = svc
		a.handshake.Grant(slot.Slot, handle, provider.Source, member)
	}
	return nil
}

func (a *wireConnection) Connect(ctx context.Context, ch io.ReadWriteCloser) ([]frame.ExportValue, error) {
	s := a.session
	if err := s.Peer.Attach(ch); err != nil {
		return nil, err
	}
	if err := a.setup.ValidateCurrent(ctx); err != nil {
		return nil, err
	}
	if err := a.handshake.Negotiate(ctx, s.Peer); err != nil {
		return nil, errors.Join(ErrHandshake, err)
	}
	a.negotiated = true
	if err := a.setup.ValidateCurrent(ctx); err != nil {
		return nil, err
	}
	if err := a.handshake.Prepare(ctx, s.Peer); err != nil {
		return nil, err
	}
	context.AfterFunc(s.Peer.Context(), func() {
		s.Lifetime.Cancel(context.Cause(s.Peer.Context()))
	})
	return a.values, nil
}

func (a *wireConnection) activate(ctx context.Context) error {
	s := a.session
	// The activation callback can already use the exact reverse imports.
	s.Enabled.Store(true)
	err := s.Peer.Acknowledge(ctx, spec.Methods.Activate, struct{}{})
	if err != nil {
		s.Enabled.Store(false)
	}
	return err
}

func (a *wireConnection) Close(ctx context.Context) error {
	s := a.session
	s.Enabled.Store(false)
	var err error
	// Preparation may have acquired resources before reverse imports opened.
	if a.negotiated && s.Peer.Context().Err() == nil {
		err = s.Peer.Acknowledge(ctx, spec.Methods.Close, struct{}{})
	}
	return errors.Join(err, s.Peer.Shutdown(io.EOF))
}
