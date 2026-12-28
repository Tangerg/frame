// Package process runs the plugin side of a Frame connection.
package process

import (
	"cmp"
	"context"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"sync"

	"github.com/Tangerg/frame/internal/duplex"
	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
	"github.com/Tangerg/frame/sdk/go/wire"
	"github.com/samber/lo"
)

type Unit struct {
	ID      frame.UnitID
	Imports map[string]frame.Capability
	Exports map[string]frame.Capability
	Prepare func(context.Context, Setup) (Prepared, error)
	// Log receives the errors and panics of this unit's code. The Host learns
	// only that the outcome of its request is unknown. With a nil Log, Serve
	// discards them and ServeStdio writes them to standard error.
	Log *slog.Logger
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

type server struct {
	unit       Unit
	peer       *duplex.Peer
	life       frame.Lifetime
	deliveries duplex.Deliveries
	mu         sync.Mutex
	state      duplex.Phase
	bound      map[string]frame.Service
	activate   func(context.Context) error
}

func (s *server) transition(ctx context.Context, before, after duplex.Phase) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := frame.ContextError(ctx); err != nil {
		return err
	}
	if s.life.Context().Err() != nil {
		return duplex.AdmissionError(frame.ErrClosed)
	}
	if s.state != before {
		return &wire.Problem{Code: spec.Errors.Invalid, Message: "hello, prepare and activate are accepted once and in this order"}
	}
	s.state = after
	return nil
}

func (s *server) retireIncomplete(expected duplex.Phase) {
	s.mu.Lock()
	incomplete := s.state == expected
	s.mu.Unlock()
	if incomplete {
		s.life.BeginClose(frame.ErrOutcomeUnknown)
	}
}

var (
	spec    = wire.Current()
	startup = duplex.UnitStartup()
)

func (s *server) handle(ctx context.Context, method string, raw jsontext.Value) (framevalue.JSON, error) {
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
		return framevalue.JSON{}, &wire.Problem{Code: spec.Errors.Invalid, Message: fmt.Sprintf("there is no method %.64q", method)}
	}
}

func (s *server) hello(ctx context.Context, raw jsontext.Value) (framevalue.JSON, error) {
	limit, err := duplex.DecodeHello(raw)
	if err != nil {
		return framevalue.JSON{}, err
	}
	if err := s.transition(ctx, startup.Initial, startup.Prepare.Before); err != nil {
		return framevalue.JSON{}, err
	}
	if err := s.peer.ReduceFrame(limit); err != nil {
		return framevalue.JSON{}, err
	}
	return duplex.Describe(limit, s.unit.ID, s.unit.Exports, s.unit.Imports)
}

func (s *server) advance(ctx context.Context, stage duplex.Stage, perform func(context.Context) error) (framevalue.JSON, error) {
	work, err := s.life.Enter(ctx)
	if err != nil {
		return framevalue.JSON{}, duplex.AdmissionError(err)
	}
	defer work.Finish()
	ctx = work.Context()
	if err := s.transition(ctx, stage.Before, stage.Running); err != nil {
		return framevalue.JSON{}, err
	}
	defer s.retireIncomplete(stage.Running)
	err = perform(ctx)
	if err == nil {
		err = s.transition(ctx, stage.Running, stage.Complete)
	}
	if err != nil {
		return framevalue.JSON{}, fmt.Errorf("%w: %w", frame.ErrOutcomeUnknown, err)
	}
	return duplex.Acknowledged, nil
}

func (s *server) activateUnit(ctx context.Context, raw jsontext.Value) (framevalue.JSON, error) {
	if err := duplex.DecodeRequest(raw, &struct{}{}); err != nil {
		return framevalue.JSON{}, err
	}
	return s.advance(ctx, startup.Activate, func(ctx context.Context) error {
		activate := s.activate
		s.activate = nil
		if activate != nil {
			return activate(ctx)
		}
		return nil
	})
}

func (s *server) call(ctx context.Context, raw jsontext.Value) (framevalue.JSON, error) {
	s.mu.Lock()
	ready := s.state == startup.Activate.Complete
	s.mu.Unlock()
	if !ready {
		return framevalue.JSON{}, &wire.Problem{Code: spec.Errors.Closed, Message: "the unit is not active"}
	}
	work, err := s.life.Enter(ctx)
	if err != nil {
		return framevalue.JSON{}, duplex.AdmissionError(err)
	}
	defer work.Finish()
	return duplex.DispatchCall(work.Context(), s.peer, s.bound, raw)
}

func (s *server) close(ctx context.Context, raw jsontext.Value) (framevalue.JSON, error) {
	if err := duplex.DecodeRequest(raw, &struct{}{}); err != nil {
		return framevalue.JSON{}, err
	}
	if _, err := s.life.Close(ctx); err != nil {
		return framevalue.JSON{}, fmt.Errorf("%w: %w", frame.ErrOutcomeUnknown, err)
	}
	return duplex.Acknowledged, nil
}

func (s *server) prepare(ctx context.Context, raw jsontext.Value) (framevalue.JSON, error) {
	slots, err := duplex.DecodeImports(raw, s.unit.Imports)
	if err != nil {
		return framevalue.JSON{}, err
	}
	setup := Setup{Lifetime: s.life, Imports: make(map[string][]Import, len(slots))}
	for name, grants := range slots {
		imports := make([]Import, 0, len(grants))
		for _, grant := range grants {
			service, err := duplex.RemoteService(s.peer, grant.Handle, s.unit.Imports[name], &s.deliveries)
			if err != nil {
				return framevalue.JSON{}, err
			}
			imports = append(imports, Import{grant.Source, service})
		}
		setup.Imports[name] = imports
	}
	return s.advance(ctx, startup.Prepare, func(ctx context.Context) error {
		p, err := s.unit.Prepare(ctx, setup)
		if err != nil {
			return err
		}
		if len(p.Exports) != len(s.unit.Exports) {
			return fmt.Errorf("%w: unit %s declares %d exports, but Prepare returned %d", frame.ErrContractMismatch, s.unit.ID, len(s.unit.Exports), len(p.Exports))
		}
		bound := make(map[string]frame.Service, len(p.Exports))
		for name, contract := range s.unit.Exports {
			svc := p.Exports[name]
			if !svc.Implements(contract) {
				return fmt.Errorf("%w: Prepare returned no service with contract %s for export %q", frame.ErrContractMismatch, contract.Reference(), name)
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
	if err := u.ID.Validate(); err != nil {
		return err
	}
	if u.Prepare == nil {
		return fmt.Errorf("%w: unit %s has no Prepare function", frame.ErrInvalid, u.ID)
	}
	for _, set := range []struct {
		kind      string
		contracts map[string]frame.Capability
	}{{"import", u.Imports}, {"export", u.Exports}} {
		for name, contract := range set.contracts {
			if !frame.ValidName(name) || !contract.Valid() {
				return fmt.Errorf("%w: %s %.64q of unit %s needs a valid name and a capability", frame.ErrInvalid, set.kind, name, u.ID)
			}
		}
	}
	return nil
}

// Serve owns channel. It returns after the channel has ended and every
// accepted call has finished.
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
	causes := s.life.ObserveCloseCauses()
	log := cmp.Or(unit.Log, slog.New(slog.DiscardHandler))
	s.peer = duplex.NewPeer(spec.MaxFrameBytes, s.handle, log.With("unit", unit.ID))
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
	return errors.Join(cause, closeErr, causes.Join(cleanupErr))
}

type stdio struct{}

func (stdio) Read(b []byte) (int, error)  { return os.Stdin.Read(b) }
func (stdio) Write(b []byte) (int, error) { return os.Stdout.Write(b) }
func (stdio) Close() error                { return errors.Join(os.Stdin.Close(), os.Stdout.Close()) }

func ServeStdio(ctx context.Context, unit Unit) error {
	if unit.Log == nil {
		unit.Log = slog.New(slog.NewTextHandler(os.Stderr, nil))
	}
	return Serve(ctx, stdio{}, unit)
}
