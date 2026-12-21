// Package process implements portable unit conversations over duplex channels.
package process

import (
	"context"
	"encoding/json/jsontext"
	"errors"
	"io"
	"maps"
	"os"
	"sync"

	"github.com/Tangerg/frame/internal/duplex"
	"github.com/Tangerg/frame/sdk/go"
	"github.com/Tangerg/frame/sdk/go/wire"
	"github.com/samber/lo"
)

// Unit's contracts are published by the author before a host supplies any grants.
type Unit struct {
	ID      frame.UnitID
	Imports map[string]frame.Capability
	Exports map[string]frame.Capability
	Prepare func(context.Context, Setup) (Prepared, error)
}

type Import struct {
	Source  frame.ExportRef
	Service frame.Service
}
type Setup struct {
	Lifetime frame.Lifetime
	Imports  map[string][]Import
}
type Prepared struct {
	Exports  map[string]frame.Service
	Activate func(context.Context) error
}

type phase uint8

const (
	newSession phase = iota
	described
	preparing
	prepared
	activating
	active
)

type server struct {
	unit       Unit
	peer       *duplex.Peer
	life       frame.Lifetime
	deliveries duplex.Deliveries
	mu         sync.Mutex
	state      phase
	bound      map[string]frame.Service
	activate   func(context.Context) error
}

func (s *server) transition(ctx context.Context, before, after phase) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := frame.ContextError(ctx); err != nil {
		return err
	}
	if s.life.Context().Err() != nil {
		return duplex.AdmissionError(frame.ErrClosed)
	}
	if s.state != before {
		return &wire.Problem{Code: spec.Errors.Invalid, Message: "invalid lifecycle transition"}
	}
	s.state = after
	return nil
}

func (s *server) retireIncomplete(expected phase) {
	s.mu.Lock()
	incomplete := s.state == expected
	s.mu.Unlock()
	if incomplete {
		s.life.BeginClose(frame.ErrOutcomeUnknown)
	}
}

var spec = wire.Current()

func (s *server) handle(ctx context.Context, method string, raw jsontext.Value) (jsontext.Value, error) {
	switch method {
	case spec.Methods.Hello:
		return s.hello(ctx, raw)
	case spec.Methods.Prepare:
		return s.prepare(ctx, raw)
	case spec.Methods.Activate:
		return s.activateUnit(ctx, raw)
	case spec.Methods.Call:
		return s.call(ctx, raw)
	case spec.Methods.Chunk:
		return s.deliveries.Receive(ctx, raw)
	case spec.Methods.Close:
		return s.close(ctx, raw)
	default:
		return nil, &wire.Problem{Code: spec.Errors.Invalid, Message: "unknown operation"}
	}
}

func (s *server) hello(ctx context.Context, raw jsontext.Value) (jsontext.Value, error) {
	limit, err := duplex.DecodeHello(raw)
	if err != nil {
		return nil, err
	}
	if err := s.transition(ctx, newSession, described); err != nil {
		return nil, err
	}
	if err := s.peer.ReduceFrame(limit); err != nil {
		return nil, err
	}
	return duplex.Describe(limit, s.unit.ID, s.unit.Exports, s.unit.Imports)
}

func (s *server) advance(ctx context.Context, before, running, complete phase, perform func(context.Context) error) (jsontext.Value, error) {
	work, err := s.life.Enter(ctx)
	if err != nil {
		return nil, duplex.AdmissionError(err)
	}
	defer work.Finish()
	ctx = work.Context()
	if err := s.transition(ctx, before, running); err != nil {
		return nil, err
	}
	defer s.retireIncomplete(running)
	err = perform(ctx)
	if err == nil {
		err = s.transition(ctx, running, complete)
	}
	if err != nil {
		return nil, errors.Join(frame.ErrOutcomeUnknown, err)
	}
	return jsontext.Value(duplex.Acknowledged), nil
}

func (s *server) activateUnit(ctx context.Context, raw jsontext.Value) (jsontext.Value, error) {
	if err := duplex.DecodeRequest(raw, &struct{}{}); err != nil {
		return nil, err
	}
	return s.advance(ctx, prepared, activating, active, func(ctx context.Context) error {
		activate := s.activate
		s.activate = nil
		if activate != nil {
			return activate(ctx)
		}
		return nil
	})
}

func (s *server) call(ctx context.Context, raw jsontext.Value) (jsontext.Value, error) {
	s.mu.Lock()
	ready := s.state == active
	s.mu.Unlock()
	if !ready {
		return nil, &wire.Problem{Code: spec.Errors.Closed, Message: "instance is not active"}
	}
	work, err := s.life.Enter(ctx)
	if err != nil {
		return nil, duplex.AdmissionError(err)
	}
	defer work.Finish()
	return duplex.DispatchCall(work.Context(), s.peer, s.bound, raw)
}

func (s *server) close(ctx context.Context, raw jsontext.Value) (jsontext.Value, error) {
	if err := duplex.DecodeRequest(raw, &struct{}{}); err != nil {
		return nil, err
	}
	if _, err := s.life.Close(ctx); err != nil {
		return nil, errors.Join(frame.ErrOutcomeUnknown, err)
	}
	return jsontext.Value(duplex.Acknowledged), nil
}

func (s *server) prepare(ctx context.Context, raw jsontext.Value) (jsontext.Value, error) {
	slots, err := duplex.DecodeImports(raw, s.unit.Imports)
	if err != nil {
		return nil, err
	}
	setup := Setup{Lifetime: s.life, Imports: make(map[string][]Import, len(slots))}
	for name, grants := range slots {
		imports := make([]Import, 0, len(grants))
		for _, grant := range grants {
			service, err := duplex.RemoteService(s.peer, grant.Handle, s.unit.Imports[name], &s.deliveries)
			if err != nil {
				return nil, err
			}
			imports = append(imports, Import{grant.Source, service})
		}
		setup.Imports[name] = imports
	}
	return s.advance(ctx, described, preparing, prepared, func(ctx context.Context) error {
		p, err := s.unit.Prepare(ctx, setup)
		if err != nil {
			return err
		}
		if len(p.Exports) != len(s.unit.Exports) {
			return duplex.Mismatch()
		}
		bound := make(map[string]frame.Service, len(p.Exports))
		for name, contract := range s.unit.Exports {
			svc := p.Exports[name]
			if !svc.Implements(contract) {
				return duplex.Mismatch()
			}
			bound[name] = svc
		}
		s.mu.Lock()
		s.bound = bound
		s.activate = p.Activate
		s.mu.Unlock()
		return nil
	})
}

func (u Unit) validate() error {
	if u.ID.Validate() != nil || u.Prepare == nil {
		return frame.ErrInvalid
	}
	for _, set := range []map[string]frame.Capability{u.Imports, u.Exports} {
		for name, contract := range set {
			if !frame.ValidName(name) || !contract.Valid() {
				return frame.ErrInvalid
			}
		}
	}
	return nil
}

// Serve owns the duplex channel until disconnection and joins accepted plugin work.
func Serve(ctx context.Context, channel io.ReadWriteCloser, unit Unit) error {
	unit.Imports = maps.Clone(unit.Imports)
	unit.Exports = maps.Clone(unit.Exports)
	if err := unit.validate(); err != nil {
		if lo.IsNil(channel) {
			return err
		}
		return errors.Join(err, channel.Close())
	}
	s := &server{unit: unit, life: frame.NewLifetime(ctx)}
	s.peer = duplex.NewPeer(spec.MaxFrameBytes, s.handle)
	if err := s.peer.Attach(channel); err != nil {
		_, cleanupErr := s.life.Close(context.Background())
		return errors.Join(err, cleanupErr)
	}
	stop := context.AfterFunc(ctx, func() { s.peer.End(frame.ContextError(ctx)) })
	<-s.peer.Context().Done()
	stop()
	cause := context.Cause(s.peer.Context())
	s.life.BeginClose(cause)
	closeErr := s.peer.Shutdown(cause)
	_, cleanupErr := s.life.Close(context.Background())
	if errors.Is(cause, io.EOF) {
		cause = nil
	}
	return errors.Join(cause, closeErr, cleanupErr)
}

type stdio struct{}

func (stdio) Read(b []byte) (int, error)  { return os.Stdin.Read(b) }
func (stdio) Write(b []byte) (int, error) { return os.Stdout.Write(b) }
func (stdio) Close() error                { return errors.Join(os.Stdin.Close(), os.Stdout.Close()) }

func ServeStdio(ctx context.Context, unit Unit) error {
	return Serve(ctx, stdio{}, unit)
}
