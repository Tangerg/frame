// Package process serves portable Go units and binds approved Frame sessions to duplex channels.
package process

import (
	"context"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"errors"
	"io"
	"maps"
	"os"
	"sync"

	"github.com/Tangerg/frame/sdk/go"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	"github.com/samber/lo"
)

// Unit's contracts are published by the author before a host supplies any grants.
type Unit struct {
	ID      framehost.UnitID
	Imports map[string]frame.Capability
	Exports map[string]frame.Capability
	Prepare func(context.Context, Setup) (Prepared, error)
}

type Import struct {
	Source  framehost.ExportRef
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
	peer       *peer
	life       frame.Lifetime
	deliveries deliveries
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
		return lifetimeAdmissionError(frame.ErrClosed)
	}
	if s.state != before {
		return &Problem{wire.Errors.Invalid, "invalid lifecycle transition"}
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

const acknowledged = "true"

func (s *server) handle(ctx context.Context, method string, raw jsontext.Value) (jsontext.Value, error) {
	switch method {
	case wire.Methods.Hello:
		return s.hello(ctx, raw)
	case wire.Methods.Prepare:
		return s.prepare(ctx, raw)
	case wire.Methods.Activate:
		return s.activateUnit(ctx, raw)
	case wire.Methods.Call:
		return s.call(ctx, raw)
	case wire.Methods.Chunk:
		return s.deliveries.receive(ctx, raw)
	case wire.Methods.Close:
		return s.close(ctx, raw)
	default:
		return nil, &Problem{wire.Errors.Invalid, "unknown operation"}
	}
}

func (s *server) hello(ctx context.Context, raw jsontext.Value) (jsontext.Value, error) {
	var host hello
	if err := decodeRequest(raw, &host); err != nil {
		return nil, err
	}
	if host.Protocol != currentWire().Protocol || host.MaxFrameBytes <= 0 {
		return nil, mismatch()
	}
	if err := s.transition(ctx, newSession, described); err != nil {
		return nil, err
	}
	limit := min(host.MaxFrameBytes, int64(wire.MaxFrameBytes))
	if err := s.peer.reduceFrame(limit); err != nil {
		return nil, err
	}
	return json.Marshal(describe(hello{Protocol: currentWire().Protocol, MaxFrameBytes: limit}, string(s.unit.ID), s.unit.Exports, s.unit.Imports))
}

func (s *server) advance(ctx context.Context, before, running, complete phase, perform func(context.Context) error) (jsontext.Value, error) {
	work, err := s.life.Enter(ctx)
	if err != nil {
		return nil, lifetimeAdmissionError(err)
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
	return jsontext.Value(acknowledged), nil
}

func (s *server) activateUnit(ctx context.Context, raw jsontext.Value) (jsontext.Value, error) {
	if err := decodeRequest(raw, &struct{}{}); err != nil {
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
		return nil, &Problem{wire.Errors.Closed, "instance is not active"}
	}
	work, err := s.life.Enter(ctx)
	if err != nil {
		return nil, lifetimeAdmissionError(err)
	}
	defer work.Finish()
	return dispatchCall(work.Context(), s.peer, s.bound, raw)
}

func (s *server) close(ctx context.Context, raw jsontext.Value) (jsontext.Value, error) {
	if err := decodeRequest(raw, &struct{}{}); err != nil {
		return nil, err
	}
	if _, err := s.life.Close(ctx); err != nil {
		return nil, errors.Join(frame.ErrOutcomeUnknown, err)
	}
	return jsontext.Value(acknowledged), nil
}

func (s *server) prepare(ctx context.Context, raw jsontext.Value) (jsontext.Value, error) {
	var request preparation
	if err := decodeRequest(raw, &request); err != nil {
		return nil, err
	}
	if request.Imports == nil || len(request.Imports) != len(s.unit.Imports) {
		return nil, mismatch()
	}
	setup := Setup{Lifetime: s.life, Imports: make(map[string][]Import, len(s.unit.Imports))}
	for name, contract := range s.unit.Imports {
		grants, ok := request.Imports[name]
		if !ok || grants == nil {
			return nil, mismatch()
		}
		imports := make([]Import, 0, len(grants))
		for _, grant := range grants {
			if !grant.validates(contract) {
				return nil, mismatch()
			}
			service, err := remoteService(s.peer, grant.Handle, contract, &s.deliveries)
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
			return mismatch()
		}
		bound := make(map[string]frame.Service, len(p.Exports))
		for name, contract := range s.unit.Exports {
			svc := p.Exports[name]
			if !svc.Implements(contract) {
				return mismatch()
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
	s.peer = newPeer(wire.MaxFrameBytes, s.handle)
	if err := s.peer.attach(channel); err != nil {
		_, cleanupErr := s.life.Close(context.Background())
		return errors.Join(err, cleanupErr)
	}
	stop := context.AfterFunc(ctx, func() { s.peer.end(frame.ContextError(ctx)) })
	<-s.peer.ctx.Done()
	stop()
	cause := context.Cause(s.peer.ctx)
	s.life.BeginClose(cause)
	closeErr := s.peer.shutdown(cause)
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
