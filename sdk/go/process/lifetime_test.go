package process

import (
	"context"
	"encoding/json/jsontext"
	"errors"
	"io"
	"log/slog"
	"net"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Tangerg/frame/internal/duplex"
	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
	"github.com/Tangerg/frame/sdk/go/wire"
)

var silent = slog.New(slog.DiscardHandler)

func TestServeRetirementJoinsPreparationBeforeResourceCleanup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		started, finish, cleaned := make(chan struct{}), make(chan struct{}), make(chan struct{})
		unit := Unit{ID: "author", Prepare: func(ctx context.Context, setup Setup) (Prepared, error) {
			if _, err := setup.Lifetime.Cleanup("prepared resource", func() error {
				close(cleaned)
				return nil
			}); err != nil {
				return Prepared{}, err
			}
			close(started)
			<-finish
			return Prepared{}, context.Cause(ctx)
		}}
		client, server := net.Pipe()
		served := make(chan error, 1)
		go func() { served <- Serve(ctx, server, unit) }()
		host := duplex.NewPeer(spec.MaxFrameBytes, nil, silent)
		testcheck.NoError(t, host.Attach(client))
		defer host.End(context.Canceled)
		handshake := duplex.NewHandshake(unit.ID, spec.MaxFrameBytes)
		testcheck.NoError(t, handshake.Negotiate(context.Background(), host))
		prepared := make(chan error, 1)
		go func() {
			prepared <- handshake.Prepare(context.Background(), host)
		}()
		<-started
		cancel()
		synctest.Wait()
		select {
		case <-cleaned:
			t.Error("retirement cleaned a resource while its preparation was still using it")
		default:
		}
		select {
		case err := <-served:
			t.Errorf("serve returned before preparation joined: %v", err)
		default:
		}
		close(finish)
		testcheck.ErrorIs(t, <-served, context.Canceled, "serve lost cancellation")
		<-prepared
		select {
		case <-cleaned:
		default:
			t.Fatal("joined preparation left its resource uncleaned")
		}
		testcheck.Check(t, host.Shutdown(context.Canceled))
	})
}

func TestPreparationRequiresTheDeclaredServiceBinding(t *testing.T) {
	method, err := frame.NewMethod[string, string](frame.MethodConfig{Name: "read", Kind: frame.Query})
	testcheck.NoError(t, err)
	contract, err := frame.NewCapability("test.service", method)
	testcheck.NoError(t, err)
	other, err := frame.NewCapability("test.other", method)
	testcheck.NoError(t, err)
	wrong, err := frame.Implement(other, method.Handle(func(_ context.Context, invocation frame.Invocation) (framevalue.JSON, error) {
		return invocation.Input(), nil
	}))
	testcheck.NoError(t, err)
	for _, service := range []frame.Service{{}, wrong} {
		life := frame.NewLifetime(t.Context())
		t.Cleanup(func() { _, _ = life.Close(context.Background()) })
		s := &server{state: startup.Prepare.Before, life: life, unit: Unit{
			Exports: map[string]frame.Capability{"run": contract},
			Prepare: func(context.Context, Setup) (Prepared, error) {
				return Prepared{Exports: map[string]frame.Service{"run": service}}, nil
			},
		}}
		ack, err := s.prepare(t.Context(), []byte(`{"imports":{}}`))
		if ack != (framevalue.JSON{}) || !errors.Is(err, frame.ErrOutcomeUnknown) || !errors.Is(err, frame.ErrContractMismatch) {
			t.Fatalf("preparation with binding %q returned %s, %v", service.Capability().Reference(), ack, err)
		}
	}
}

func TestInvalidPreparationGrantLeavesTheOriginalUnitAdmissible(t *testing.T) {
	life := frame.NewLifetime(t.Context())
	t.Cleanup(func() { _, _ = life.Close(context.Background()) })
	method, err := frame.NewMethod[string, string](frame.MethodConfig{Name: "read", Kind: frame.Query})
	testcheck.NoError(t, err)
	contract, err := frame.NewCapability("test.original-import", method)
	testcheck.NoError(t, err)
	var calls int
	s := &server{state: startup.Prepare.Before, life: life, unit: Unit{
		Imports: map[string]frame.Capability{"original": contract},
		Prepare: func(_ context.Context, setup Setup) (Prepared, error) {
			calls++
			if bindings, ok := setup.Imports["original"]; !ok || len(bindings) != 0 {
				t.Errorf("unexpected approved imports: %v", setup.Imports)
			}
			return Prepared{}, nil
		},
	}}
	if _, err := s.prepare(t.Context(), []byte(`{"imports":{"different":[]}}`)); err == nil || duplex.ResponseProblem(err).Code != spec.Errors.Contract || calls != 0 {
		t.Fatalf("foreign grant entered preparation: calls=%d, %v", calls, err)
	}
	if result, err := s.prepare(t.Context(), []byte(`{"imports":{"original":[]}}`)); err != nil || result != duplex.Acknowledged || calls != 1 {
		t.Fatalf("the original unit refused valid preparation: calls=%d, result=%v, %v", calls, result, err)
	}
}

func TestDispatchedLifecycleFailureCannotClaimAdmissionRejection(t *testing.T) {
	for _, method := range []string{spec.Methods.Prepare, spec.Methods.Activate} {
		t.Run(method, func(t *testing.T) {
			life := frame.NewLifetime(t.Context())
			t.Cleanup(func() { _, _ = life.Close(context.Background()) })
			failure := &wire.Problem{Code: spec.Errors.Closed, Message: "original callback failed after entry"}
			calls := 0
			s := &server{life: life, state: startup.Prepare.Before, unit: Unit{Prepare: func(context.Context, Setup) (Prepared, error) {
				calls++
				return Prepared{}, failure
			}}, activate: func(context.Context) error {
				calls++
				return failure
			}}
			payload := []byte(`{"imports":{}}`)
			if method == spec.Methods.Activate {
				s.state = startup.Activate.Before
				payload = []byte(`{}`)
			}
			if _, err := s.handle(t.Context(), method, payload); !errors.Is(err, failure) || !errors.Is(err, frame.ErrOutcomeUnknown) || duplex.ResponseProblem(err).Code != spec.Errors.Unknown || calls != 1 {
				t.Fatalf("dispatched lifecycle work claimed a refusal: calls=%d, %v", calls, err)
			}
		})
	}
}

func TestLifecycleCannotAcknowledgeCancelledWork(t *testing.T) {
	for _, method := range []string{spec.Methods.Prepare, spec.Methods.Activate} {
		t.Run(method, func(t *testing.T) {
			ctx, cancel := context.WithCancelCause(t.Context())
			defer cancel(nil)
			cause := errors.New("original lifecycle request cancelled")
			lifetime := frame.NewLifetime(t.Context())
			defer lifetime.Close(t.Context())
			s := &server{state: startup.Prepare.Before, life: lifetime, unit: Unit{
				Prepare: func(context.Context, Setup) (Prepared, error) {
					cancel(cause)
					return Prepared{}, nil
				},
			}, activate: func(context.Context) error {
				cancel(cause)
				return nil
			}}
			payload := []byte(`{"imports":{}}`)
			if method == spec.Methods.Activate {
				s.state = startup.Activate.Before
				payload = []byte(`{}`)
			}
			if _, err := s.handle(ctx, method, payload); !errors.Is(err, context.Canceled) || !errors.Is(err, cause) {
				t.Fatalf("lifecycle acknowledged cancelled work or lost its cause: %v", err)
			}
		})
	}
}

func admissionClient(t *testing.T, life frame.Lifetime, callback bool, handler frame.Handler) frame.Service {
	t.Helper()
	method, err := frame.NewMethod[string, string](frame.MethodConfig{Name: "write", Kind: frame.Command})
	testcheck.NoError(t, err)
	contract, err := frame.NewCapability("test.admission", method)
	testcheck.NoError(t, err)
	service, err := frame.Implement(contract, method.Handle(handler))
	testcheck.NoError(t, err)
	bound := map[string]frame.Service{"service": service}
	caller := duplex.NewPeer(spec.MaxFrameBytes, nil, silent)
	var receiver *duplex.Peer
	if callback {
		session := &duplex.Callbacks{Lifetime: life, Services: bound}
		session.Enabled.Store(true)
		receiver = duplex.NewPeer(spec.MaxFrameBytes, session.Dispatch, silent)
		session.Peer = receiver
	} else {
		server := &server{state: startup.Activate.Complete, life: life, bound: bound}
		receiver = duplex.NewPeer(spec.MaxFrameBytes, server.handle, silent)
		server.peer = receiver
	}
	left, right := net.Pipe()
	testcheck.NoError(t, caller.Attach(left))
	testcheck.NoError(t, receiver.Attach(right))
	t.Cleanup(func() {
		testcheck.Check(t, caller.Shutdown(context.Canceled))
		testcheck.Check(t, receiver.Shutdown(context.Canceled))
	})
	client, err := duplex.RemoteService(caller, "service", contract, &duplex.Deliveries{})
	testcheck.NoError(t, err)
	return client
}

func TestLifetimeRejectionsStayBeforeHandlerDispatch(t *testing.T) {
	for _, direction := range []struct {
		name     string
		callback bool
	}{{"service", false}, {"host-callback", true}} {
		for _, rejection := range []struct {
			name  string
			cause error
			code  string
		}{{"capacity", frame.ErrCapacity, spec.Errors.Capacity}, {"closed", frame.ErrClosed, spec.Errors.Closed}} {
			t.Run(direction.name+"/"+rejection.name, func(t *testing.T) {
				life, err := frame.NewLifetimeWithLimits(t.Context(), frame.LifetimeLimits{MaxWork: 1})
				testcheck.NoError(t, err)
				defer life.Close(context.Background())
				if errors.Is(rejection.cause, frame.ErrClosed) {
					life.BeginClose(frame.ErrClosed)
				} else {
					work, err := life.Enter(t.Context())
					testcheck.NoError(t, err)
					defer work.Finish()
				}
				client := admissionClient(t, life, direction.callback, func(context.Context, frame.Invocation) (framevalue.JSON, error) {
					t.Error("rejected command entered its handler")
					return framevalue.EncodeJSON("unexpected")
				})
				input, _ := framevalue.EncodeJSON("input")
				invocation, err := frame.NewCommandInvocation("original-command", "write", input)
				testcheck.NoError(t, err)
				_, err = client.Invoke(t.Context(), invocation)
				problem, ok := errors.AsType[*wire.Problem](err)
				if !ok || problem.Code != rejection.code || errors.Is(err, frame.ErrOutcomeUnknown) {
					t.Fatalf("known pre-dispatch rejection: %v", err)
				}
			})
		}
	}
}

func TestDispatchedHandlerErrorsCannotClaimAdmissionRejection(t *testing.T) {
	for _, callback := range []bool{false, true} {
		for _, cause := range []error{frame.ErrCapacity, frame.ErrClosed, frame.ErrContractMismatch, context.Canceled, &wire.Problem{Code: spec.Errors.Contract, Message: "handler failed after its effect"}} {
			life := frame.NewLifetime(t.Context())
			defer life.Close(context.Background())
			var effects atomic.Int32
			client := admissionClient(t, life, callback, func(context.Context, frame.Invocation) (framevalue.JSON, error) {
				effects.Add(1)
				return framevalue.JSON{}, cause
			})
			input, _ := framevalue.EncodeJSON("input")
			invocation, err := frame.NewCommandInvocation("original-command", "write", input)
			testcheck.NoError(t, err)
			_, err = client.Invoke(t.Context(), invocation)
			if !errors.Is(err, frame.ErrOutcomeUnknown) || effects.Load() != 1 {
				t.Fatalf("callback=%t handler cause=%v effects=%d: %v", callback, cause, effects.Load(), err)
			}
			if errors.Is(cause, context.Canceled) && !errors.Is(err, context.Canceled) {
				t.Fatalf("callback=%t cancelled result lost its cancellation cause: %v", callback, err)
			}
		}
	}
}

func TestLifecycleAdmissionClassifiesOnlyEntryFailures(t *testing.T) {
	for _, operation := range []struct {
		method string
		state  duplex.Phase
		raw    jsontext.Value
	}{{spec.Methods.Prepare, startup.Prepare.Before, jsontext.Value(`{"imports":{}}`)}, {spec.Methods.Activate, startup.Activate.Before, jsontext.Value(`{}`)}} {
		for _, cause := range []error{frame.ErrCapacity, frame.ErrClosed} {
			t.Run(operation.method+"/"+cause.Error(), func(t *testing.T) {
				life, err := frame.NewLifetimeWithLimits(t.Context(), frame.LifetimeLimits{MaxWork: 1})
				testcheck.NoError(t, err)
				defer life.Close(context.Background())
				if errors.Is(cause, frame.ErrClosed) {
					life.BeginClose(cause)
				} else {
					work, err := life.Enter(t.Context())
					testcheck.NoError(t, err)
					defer work.Finish()
				}
				server := &server{life: life, state: operation.state}
				_, err = server.handle(t.Context(), operation.method, operation.raw)
				problem, ok := errors.AsType[*wire.Problem](err)
				if !errors.Is(err, cause) || !ok || duplex.ResponseProblem(err).Code != problem.Code || server.state != operation.state {
					t.Fatalf("entry advanced lifecycle or lost known cause: state=%v error=%v", server.state, err)
				}
			})
		}
	}
}

func TestLifetimeAdmissionPreservesCancellationCause(t *testing.T) {
	life := frame.NewLifetime(t.Context())
	defer life.Close(context.Background())
	ctx, cancel := context.WithCancelCause(t.Context())
	cause := errors.New("request withdrawn")
	cancel(cause)
	server := &server{life: life, state: startup.Activate.Complete}
	_, err := server.call(ctx, nil)
	if !errors.Is(err, cause) || !errors.Is(err, context.Canceled) || duplex.ResponseProblem(err).Code != spec.Errors.Cancelled {
		t.Fatalf("cancellation cause changed: %v", err)
	}
}

func TestCloseCannotAcknowledgeAnActiveActivationHook(t *testing.T) {
	started := make(chan struct{})
	unblock := make(chan struct{})
	s := &server{state: startup.Activate.Before, life: frame.NewLifetime(t.Context()), activate: func(context.Context) error {
		close(started)
		<-unblock
		return errors.New("injected activation failure")
	}}
	activation := make(chan error, 1)
	go func() {
		_, err := s.handle(t.Context(), spec.Methods.Activate, jsontext.Value("{}"))
		activation <- err
	}()
	<-started
	_, err := s.handle(t.Context(), spec.Methods.Call, jsontext.Value("{}"))
	testcheck.Error(t, err, "call admitted during activation")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = s.handle(ctx, spec.Methods.Close, jsontext.Value("{}"))
	testcheck.Error(t, err, "close acknowledged a live activation")
	close(unblock)
	testcheck.Error(t, <-activation, "failed activation accepted")
}

func TestServeRetainsTheCapabilityItDescribed(t *testing.T) {
	method, err := frame.NewMethod[string, string](frame.MethodConfig{Name: "read", Kind: frame.Query})
	testcheck.NoError(t, err)
	contract, err := frame.NewCapability("test.capture", method)
	testcheck.NoError(t, err)
	exports := map[string]frame.Capability{"reader": contract}
	a, b := net.Pipe()
	served := make(chan error, 1)
	go func() {
		served <- Serve(context.WithoutCancel(t.Context()), a, Unit{ID: "worker", Exports: exports, Prepare: func(context.Context, Setup) (Prepared, error) {
			reader, err := frame.Implement(contract, method.Handle(func(_ context.Context, invocation frame.Invocation) (framevalue.JSON, error) {
				return invocation.Input(), nil
			}))
			return Prepared{Exports: map[string]frame.Service{"reader": reader}}, err
		}})
	}()
	client := duplex.NewPeer(spec.MaxFrameBytes, nil, silent)
	testcheck.NoError(t, client.Attach(b))
	t.Cleanup(func() {
		testcheck.Check(t, client.Shutdown(io.EOF))
		testcheck.Check(t, <-served)
	})
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	handshake := duplex.NewHandshake("worker", spec.MaxFrameBytes)
	handshake.Export("reader", contract)
	testcheck.NoError(t, handshake.Negotiate(ctx, client))
	replacement, err := frame.NewMethod[int, bool](frame.MethodConfig{Name: "read", Kind: frame.Command})
	testcheck.NoError(t, err)
	replacementContract, err := frame.NewCapability("test.capture", replacement)
	testcheck.NoError(t, err)
	exports["reader"] = replacementContract
	testcheck.NoError(t, handshake.Prepare(ctx, client))
	testcheck.NoError(t, client.Acknowledge(ctx, spec.Methods.Activate, struct{}{}))
	input, err := framevalue.EncodeJSON("content")
	testcheck.NoError(t, err)
	service, err := duplex.RemoteService(client, "reader", contract, nil)
	testcheck.NoError(t, err)
	invocation, err := frame.NewQueryInvocation(method.Name(), input)
	testcheck.NoError(t, err)
	result, err := service.Invoke(ctx, invocation)
	if err != nil || result != input {
		t.Fatalf("caller replaced the described service: result=%s error=%v", result.String(), err)
	}
}
