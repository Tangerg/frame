package process

import (
	"context"
	"crypto/rand"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"
	"maps"
	"sync/atomic"

	"github.com/Tangerg/frame/sdk/go"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
	"github.com/samber/lo"
)

// ErrHandshake means the opening exchange failed before the Host could
// send Prepare. It says nothing about process exit or earlier sessions.
var ErrHandshake = errors.New("process: handshake failed")

type hello struct {
	Protocol      framevalue.Digest `json:"protocol"`
	MaxFrameBytes int64             `json:"maxFrameBytes"`
}

// description answers hello with the negotiated terms and the capability
// identities the unit was built against, keyed by export and import slot.
type description struct {
	hello
	Unit    string            `json:"unit"`
	Exports map[string]string `json:"exports"`
	Imports map[string]string `json:"imports"`
}

func describe(terms hello, unit string, exports, imports map[string]frame.Capability) description {
	return description{hello: terms, Unit: unit, Exports: identities(exports), Imports: identities(imports)}
}

func identities(contracts map[string]frame.Capability) map[string]string {
	return lo.MapValues(contracts, func(contract frame.Capability, _ string) string { return contract.Identity().Digest().String() })
}

type offered struct {
	Handle        string                 `json:"handle"`
	Source        framehost.ExportRef    `json:"source"`
	ValueContract *framehost.ContractRef `json:"valueContract,omitzero"`
}

func (g offered) validates(contract frame.Capability) bool {
	if !frame.ValidName(g.Handle) || g.Source.Validate() != nil {
		return false
	}
	ref := g.Source.Contract
	if ref.Kind == framehost.PointKind && ref.Mode == framehost.PortableMode {
		if g.ValueContract == nil {
			return false
		}
		ref = *g.ValueContract
	} else if g.ValueContract != nil {
		return false
	}
	return ref.Validate() == nil && ref.Mode == framehost.PortableMode && ref.Kind == framehost.ServiceKind && ref.Name == contract.Reference() && ref.Digest == contract.Identity().Digest()
}

type preparation struct {
	Imports map[string][]offered `json:"imports"`
}

type hostSession struct {
	peer             *peer
	acceptingImports atomic.Bool
	lifetime         frame.Lifetime
	grants           map[string]frame.Service
	deliveries       deliveries
}

func (s *hostSession) dispatch(ctx context.Context, method string, raw jsontext.Value) (jsontext.Value, error) {
	if method == wire.Methods.Chunk {
		return s.deliveries.receive(ctx, raw)
	}
	if method != wire.Methods.Call || !s.acceptingImports.Load() {
		return nil, &Problem{wire.Errors.Closed, "instance is not active"}
	}
	work, err := s.lifetime.Enter(ctx)
	if err != nil {
		return nil, lifetimeAdmissionError(err)
	}
	defer work.Finish()
	return dispatchCall(work.Context(), s.peer, s.grants, raw)
}

// Stdio negotiates the Frame protocol on an attached child channel.
type Stdio struct{}

func (Stdio) Profile() framehost.Profile { return framehost.LocalProcess }

type wireConnection struct {
	setup      framehost.Setup
	session    *hostSession
	expected   description
	grants     preparation
	values     []framehost.ExportValue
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
	if err := ValidateFrameLimit(maxFrameBytes); err != nil {
		return nil, err
	}
	unit := setup.Unit()
	if err := unit.RequirePortable(); err != nil {
		return nil, err
	}
	s := &hostSession{}
	s.peer = newPeer(maxFrameBytes, s.dispatch)
	s.grants = map[string]frame.Service{}
	s.lifetime = setup.Lifetime()
	exports := make(map[string]frame.Capability, len(unit.Exports))
	values := make([]framehost.ExportValue, 0, len(unit.Exports))
	for _, export := range unit.Exports {
		contract, err := setup.Capability(export.Contract)
		if err != nil {
			return nil, err
		}
		exports[export.Name] = contract
		service, err := remoteService(s.peer, export.Name, contract, &s.deliveries)
		if err != nil {
			return nil, err
		}
		values = append(values, metadata.Export(export, service))
	}
	imports := make(map[string]frame.Capability, len(unit.Imports))
	prepared := preparation{Imports: map[string][]offered{}}
	for _, slot := range unit.Imports {
		contract, err := setup.Capability(slot.Contract)
		if err != nil {
			return nil, err
		}
		imports[slot.Slot] = contract
		offers, err := s.offer(setup, slot.Slot, contract)
		if err != nil {
			return nil, err
		}
		prepared.Imports[slot.Slot] = offers
	}
	expected := describe(hello{Protocol: currentWire().Protocol, MaxFrameBytes: int64(maxFrameBytes)}, string(unit.ID), exports, imports)
	if err := setup.OnActivate(s.activate); err != nil {
		return nil, err
	}
	return &wireConnection{setup: setup, session: s, expected: expected, grants: prepared, values: values}, nil
}

// offer grants the child one handle per provider the Host bound to slot. A
// provider inside the same unit is served back through the child itself.
func (s *hostSession) offer(setup framehost.Setup, slot string, contract frame.Capability) ([]offered, error) {
	resolved, err := setup.Imports(slot)
	if err != nil {
		return nil, err
	}
	offers := make([]offered, 0, len(resolved))
	for _, provider := range resolved {
		svc, ok := provider.Value.(frame.Service)
		if provider.Local {
			svc, err = remoteService(s.peer, provider.Source.Export, contract, &s.deliveries)
			if err != nil {
				return nil, err
			}
		} else if !ok || !svc.Implements(contract) {
			return nil, fmt.Errorf("%w: slot %s requires a portable service", frame.ErrContractMismatch, slot)
		}
		handle := rand.Text()
		s.grants[handle] = svc
		offer := offered{Handle: handle, Source: provider.Source}
		if provider.Source.Contract.Kind == framehost.PointKind {
			value, err := setup.ValueContract(provider.Source.Contract)
			if err != nil {
				return nil, err
			}
			offer.ValueContract = &value
		}
		offers = append(offers, offer)
	}
	return offers, nil
}

func (a *wireConnection) Connect(ctx context.Context, ch io.ReadWriteCloser) ([]framehost.ExportValue, error) {
	s, expected := a.session, a.expected
	if err := s.peer.attach(ch); err != nil {
		return nil, err
	}
	if err := a.setup.ValidateCurrent(ctx); err != nil {
		return nil, err
	}
	var actual description
	if err := s.peer.request(ctx, wire.Methods.Hello, expected.hello, &actual); err != nil {
		return nil, errors.Join(ErrHandshake, err)
	}
	if actual.Protocol != expected.Protocol || actual.Unit != expected.Unit || actual.Exports == nil || actual.Imports == nil || !maps.Equal(actual.Exports, expected.Exports) || !maps.Equal(actual.Imports, expected.Imports) {
		return nil, fmt.Errorf("%w: %w: peer differs from declared unit", ErrHandshake, frame.ErrContractMismatch)
	}
	if err := s.peer.reduceFrame(actual.MaxFrameBytes); err != nil {
		return nil, errors.Join(ErrHandshake, err)
	}
	a.negotiated = true
	if err := a.setup.ValidateCurrent(ctx); err != nil {
		return nil, err
	}
	if err := s.peer.acknowledge(ctx, wire.Methods.Prepare, a.grants); err != nil {
		return nil, err
	}
	context.AfterFunc(s.peer.ctx, func() {
		s.lifetime.Cancel(context.Cause(s.peer.ctx))
	})
	return a.values, nil
}

func (s *hostSession) activate(ctx context.Context) error {
	// The activation callback can already use the exact reverse imports.
	s.acceptingImports.Store(true)
	err := s.peer.acknowledge(ctx, wire.Methods.Activate, struct{}{})
	if err != nil {
		s.acceptingImports.Store(false)
	}
	return err
}

func (a *wireConnection) Close(ctx context.Context) error {
	s := a.session
	s.acceptingImports.Store(false)
	var err error
	// Preparation may have acquired resources before reverse imports opened.
	if a.negotiated && s.peer.ctx.Err() == nil {
		err = s.peer.acknowledge(ctx, wire.Methods.Close, struct{}{})
	}
	return errors.Join(err, s.peer.shutdown(io.EOF))
}
