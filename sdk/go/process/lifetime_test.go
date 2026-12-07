package process

import (
	"context"
	"encoding/json/jsontext"
	"errors"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go"
	"github.com/Tangerg/frame/sdk/go/value"
)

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
		host := newPeer(client, wire.MaxFrameBytes, nil)
		host.start()
		defer host.end(context.Canceled)
		var description description
		testcheck.NoError(t, host.request(context.Background(), wire.Methods.Hello, hello{currentWire().Protocol, int64(wire.MaxFrameBytes)}, &description))
		prepared := make(chan error, 1)
		go func() {
			prepared <- host.acknowledge(context.Background(), wire.Methods.Prepare, preparation{Imports: map[string][]offered{}})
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
		<-host.joined
	})
}

func TestPreparationDoesNotRunAfterItsLifetimeRetires(t *testing.T) {
	lifetime := frame.NewLifetime(t.Context())
	_, err := lifetime.Close(t.Context())
	testcheck.NoError(t, err)
	called := false
	s := &server{state: described, life: lifetime, unit: Unit{Prepare: func(context.Context, Setup) (Prepared, error) {
		called = true
		return Prepared{}, nil
	}}}
	_, err = s.prepare(t.Context(), []byte(`{"imports":{}}`))
	testcheck.ErrorIs(t, err, frame.ErrClosed, "retired preparation admitted")
	if called {
		t.Fatal("retired lifetime executed plugin preparation")
	}
}

func TestInvalidPreparationGrantLeavesTheOriginalUnitAdmissible(t *testing.T) {
	life := frame.NewLifetime(t.Context())
	t.Cleanup(func() { _, _ = life.Close(context.Background()) })
	method, err := frame.NewMethod[string, string](frame.MethodConfig{Name: "read", Kind: frame.Query})
	testcheck.NoError(t, err)
	contract, err := frame.NewCapability("test.original-import", method.Descriptor())
	testcheck.NoError(t, err)
	var calls int
	s := &server{state: described, life: life, unit: Unit{
		Imports: map[string]*frame.Capability{"original": contract},
		Prepare: func(_ context.Context, setup Setup) (Prepared, error) {
			calls++
			if bindings, ok := setup.Imports["original"]; !ok || len(bindings) != 0 {
				t.Errorf("unexpected approved imports: %v", setup.Imports)
			}
			return Prepared{}, nil
		},
	}}
	if _, err := s.prepare(t.Context(), []byte(`{"imports":{"different":[]}}`)); err == nil || responseProblem(err).Code != wire.Errors.Contract || calls != 0 {
		t.Fatalf("foreign grant entered preparation: calls=%d, %v", calls, err)
	}
	if result, err := s.prepare(t.Context(), []byte(`{"imports":{"original":[]}}`)); err != nil || string(result) != acknowledged || calls != 1 {
		t.Fatalf("the original unit refused valid preparation: calls=%d, result=%s, %v", calls, result, err)
	}
}

func TestDispatchedLifecycleFailureCannotClaimAdmissionRejection(t *testing.T) {
	for _, method := range []string{wire.Methods.Prepare, wire.Methods.Activate} {
		t.Run(method, func(t *testing.T) {
			life := frame.NewLifetime(t.Context())
			t.Cleanup(func() { _, _ = life.Close(context.Background()) })
			failure := &Problem{wire.Errors.Closed, "original callback failed after entry"}
			calls := 0
			s := &server{life: life, state: described, unit: Unit{Prepare: func(context.Context, Setup) (Prepared, error) {
				calls++
				return Prepared{}, failure
			}}, activate: func(context.Context) error {
				calls++
				return failure
			}}
			payload := []byte(`{"imports":{}}`)
			if method == wire.Methods.Activate {
				s.state = prepared
				payload = []byte(`{}`)
			}
			if _, err := s.handle(t.Context(), method, payload); !errors.Is(err, failure) || !errors.Is(err, frame.ErrOutcomeUnknown) || responseProblem(err).Code != wire.Errors.Unknown || calls != 1 {
				t.Fatalf("dispatched lifecycle work claimed a refusal: calls=%d, %v", calls, err)
			}
		})
	}
}

func TestActivationCannotAcknowledgeItsRetiredLifetime(t *testing.T) {
	lifetime := frame.NewLifetime(t.Context())
	s := &server{state: prepared, life: lifetime, activate: func(context.Context) error {
		lifetime.BeginClose(frame.ErrClosed)
		return nil
	}}
	if _, err := s.activateUnit(t.Context(), []byte(`{}`)); err == nil {
		t.Fatal("activation acknowledged after its original lifetime closed admission")
	}
	_, err := lifetime.Close(t.Context())
	testcheck.NoError(t, err)
}

func TestLifecycleCannotAcknowledgeCancelledWork(t *testing.T) {
	for _, method := range []string{wire.Methods.Prepare, wire.Methods.Activate} {
		t.Run(method, func(t *testing.T) {
			ctx, cancel := context.WithCancelCause(t.Context())
			defer cancel(nil)
			cause := errors.New("original lifecycle request cancelled")
			lifetime := frame.NewLifetime(t.Context())
			defer lifetime.Close(t.Context())
			s := &server{state: described, life: lifetime, unit: Unit{
				Prepare: func(context.Context, Setup) (Prepared, error) {
					cancel(cause)
					return Prepared{}, nil
				},
			}, activate: func(context.Context) error {
				cancel(cause)
				return nil
			}}
			payload := []byte(`{"imports":{}}`)
			if method == wire.Methods.Activate {
				s.state = prepared
				payload = []byte(`{}`)
			}
			if _, err := s.handle(ctx, method, payload); !errors.Is(err, context.Canceled) || !errors.Is(err, cause) {
				t.Fatalf("lifecycle acknowledged cancelled work or lost its cause: %v", err)
			}
		})
	}
}

func admissionClient(t *testing.T, life frame.Lifetime, callback bool, handler frame.Handler) *remote {
	t.Helper()
	method, err := frame.NewMethod[string, string](frame.MethodConfig{Name: "write", Kind: frame.Command})
	testcheck.NoError(t, err)
	contract, err := frame.NewCapability("test.admission", method.Descriptor())
	testcheck.NoError(t, err)
	bound := map[string]boundService{"service": {contract, handler}}
	left, right := net.Pipe()
	caller := newPeer(left, wire.MaxFrameBytes, nil)
	var receiver *peer
	if callback {
		session := &hostSession{lifetime: life, grants: bound}
		session.acceptingImports.Store(true)
		receiver = newPeer(right, wire.MaxFrameBytes, session.dispatch)
		session.peer = receiver
	} else {
		server := &server{state: active, life: life, bound: bound}
		receiver = newPeer(right, wire.MaxFrameBytes, server.handle)
		server.peer = receiver
	}
	startTestPeers(t, caller, receiver)
	return &remote{peer: caller, handle: "service", contract: contract, deliveries: &deliveries{}}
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
		}{{"capacity", frame.ErrCapacity, wire.Errors.Capacity}, {"closed", frame.ErrClosed, wire.Errors.Closed}} {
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
				client := admissionClient(t, life, direction.callback, func(context.Context, frame.Invocation) (value.JSON, error) {
					t.Error("rejected command entered its handler")
					return value.EncodeJSON("unexpected")
				})
				input, _ := value.EncodeJSON("input")
				_, err = client.Invoke(t.Context(), commandInvocation(t, "original-command", "write", input))
				problem, ok := errors.AsType[*Problem](err)
				if !ok || problem.Code != rejection.code || errors.Is(err, frame.ErrOutcomeUnknown) {
					t.Fatalf("known pre-dispatch rejection: %v", err)
				}
			})
		}
	}
}

func TestDispatchedHandlerErrorsCannotClaimAdmissionRejection(t *testing.T) {
	for _, callback := range []bool{false, true} {
		for _, cause := range []error{frame.ErrCapacity, frame.ErrClosed} {
			life := frame.NewLifetime(t.Context())
			defer life.Close(context.Background())
			var effects atomic.Int32
			client := admissionClient(t, life, callback, func(context.Context, frame.Invocation) (value.JSON, error) {
				effects.Add(1)
				return value.JSON{}, cause
			})
			input, _ := value.EncodeJSON("input")
			_, err := client.Invoke(t.Context(), commandInvocation(t, "original-command", "write", input))
			if !errors.Is(err, frame.ErrOutcomeUnknown) || effects.Load() != 1 {
				t.Fatalf("callback=%t handler cause=%v effects=%d: %v", callback, cause, effects.Load(), err)
			}
		}
	}
}

func TestLifecycleAdmissionClassifiesOnlyEntryFailures(t *testing.T) {
	for _, operation := range []struct {
		method string
		state  phase
		raw    jsontext.Value
	}{{wire.Methods.Prepare, described, jsontext.Value(`{"imports":{}}`)}, {wire.Methods.Activate, prepared, jsontext.Value(`{}`)}} {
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
				problem, ok := errors.AsType[*Problem](err)
				if !errors.Is(err, cause) || !ok || responseProblem(err).Code != problem.Code || server.state != operation.state {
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
	server := &server{life: life, state: active}
	_, err := server.call(ctx, nil)
	if !errors.Is(err, cause) || !errors.Is(err, context.Canceled) || responseProblem(err).Code != wire.Errors.Cancelled {
		t.Fatalf("cancellation cause changed: %v", err)
	}
}

func connectedService(t *testing.T, descriptor frame.MethodDescriptor, implementation frame.Service) *remote {
	t.Helper()
	contract, err := frame.NewCapability("test.outcome", descriptor)
	testcheck.NoError(t, err)
	a, b := net.Pipe()
	delivery := &deliveries{}
	left := newPeer(a, wire.MaxFrameBytes, func(ctx context.Context, _ string, raw jsontext.Value) (jsontext.Value, error) {
		return delivery.receive(ctx, raw)
	})
	var right *peer
	right = newPeer(b, wire.MaxFrameBytes, func(ctx context.Context, _ string, raw jsontext.Value) (jsontext.Value, error) {
		return dispatchCall(ctx, right, map[string]boundService{"one": {contract, implementation}}, raw)
	})
	startTestPeers(t, left, right)
	return &remote{left, "one", contract, delivery}
}

func TestStreamFailureCannotBeErasedByProducerSuccess(t *testing.T) {
	method, err := frame.NewStreamingMethod[string, string, string](frame.MethodConfig{Name: "stream", Kind: frame.Query})
	testcheck.NoError(t, err)
	consumerFailure := errors.New("consumer rejected the chunk")
	input, _ := value.EncodeJSON("content")
	invalid, _ := value.EncodeJSON(1)
	for _, failure := range []string{"consumer-error", "consumer-panic", "consumer-error-panic", "invalid-chunk"} {
		t.Run(failure, func(t *testing.T) {
			implementation := testStream{func(ctx context.Context, in value.JSON, emit frame.Emit) (value.JSON, error) {
				chunk := in
				if failure == "invalid-chunk" {
					chunk = invalid
				}
				_ = emit(ctx, chunk)
				return in, nil
			}}
			service := connectedService(t, method.Descriptor(), implementation)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			result, err := service.Stream(ctx, queryInvocation(t, "stream", input), func(context.Context, value.JSON) error {
				switch failure {
				case "consumer-error":
					return consumerFailure
				case "consumer-panic":
					panic("consumer failed")
				case "consumer-error-panic":
					panic(consumerFailure)
				default:
					t.Error("invalid chunk reached the consumer")
					return nil
				}
			})
			if err == nil || result.Validate() == nil || !errors.Is(err, frame.ErrOutcomeUnknown) {
				t.Fatalf("failed delivery became a successful final result: %s %v", result.String(), err)
			}
			if (failure == "consumer-error" || failure == "consumer-error-panic") && !errors.Is(err, consumerFailure) {
				t.Fatalf("original consumer failure was lost: %v", err)
			}
			if failure == "consumer-panic" && (!errors.Is(err, frame.ErrCallbackPanic) || !strings.Contains(err.Error(), "consumer failed")) {
				t.Fatalf("consumer panic or its value was lost: %v", err)
			}
		})
	}
}

func TestStreamFinalResultJoinsPendingConsumer(t *testing.T) {
	method, err := frame.NewStreamingMethod[string, string, string](frame.MethodConfig{Name: "stream", Kind: frame.Query})
	testcheck.NoError(t, err)
	entered, consumed, emitted := make(chan struct{}), make(chan struct{}), make(chan struct{})
	service := connectedService(t, method.Descriptor(), testStream{func(ctx context.Context, in value.JSON, emit frame.Emit) (value.JSON, error) {
		go func() { defer close(emitted); _ = emit(ctx, in) }()
		<-entered
		return in, nil
	}})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	input, _ := value.EncodeJSON("content")
	_, err = service.Stream(ctx, queryInvocation(t, "stream", input), func(ctx context.Context, _ value.JSON) error {
		close(entered)
		<-ctx.Done()
		close(consumed)
		return nil
	})
	if err == nil || !errors.Is(err, frame.ErrOutcomeUnknown) {
		t.Fatalf("pending delivery accepted a final result: %v", err)
	}
	select {
	case <-consumed:
	default:
		t.Fatal("call returned before its accepted consumer joined")
	}
	select {
	case <-emitted:
	case <-ctx.Done():
		t.Fatal("producer delivery did not join")
	}
}

func TestEscapedEmitterCannotPublishAfterFinalResult(t *testing.T) {
	method, err := frame.NewStreamingMethod[string, string, string](frame.MethodConfig{Name: "stream", Kind: frame.Query})
	testcheck.NoError(t, err)
	emitter := make(chan frame.Emit, 1)
	service := connectedService(t, method.Descriptor(), testStream{func(_ context.Context, in value.JSON, emit frame.Emit) (value.JSON, error) {
		emitter <- emit
		return in, nil
	}})
	input, _ := value.EncodeJSON("content")
	result, err := service.Stream(t.Context(), queryInvocation(t, "stream", input), func(context.Context, value.JSON) error {
		t.Error("escaped emitter delivered a chunk")
		return nil
	})
	if err != nil || result != input {
		t.Fatal(result, err)
	}
	testcheck.ErrorIs(t, (<-emitter)(t.Context(), input), errStreamClosed, "escaped emitter kept delivery authority")
}

func TestHandlerFailureCannotClaimNonDispatchAfterAnEffect(t *testing.T) {
	method, err := frame.NewMethod[string, string](frame.MethodConfig{Name: "mutate", Kind: frame.Command})
	testcheck.NoError(t, err)
	for _, failure := range []error{context.Canceled, &Problem{wire.Errors.Contract, "handler failed after its effect"}} {
		t.Run(failure.Error(), func(t *testing.T) {
			var effects atomic.Int32
			service := connectedService(t, method.Descriptor(), frame.Handler(func(context.Context, frame.Invocation) (value.JSON, error) {
				effects.Add(1)
				return value.JSON{}, failure
			}))
			input, _ := value.EncodeJSON("content")
			_, err := service.Invoke(t.Context(), commandInvocation(t, "original-effect", "mutate", input))
			if effects.Load() != 1 || !errors.Is(err, frame.ErrOutcomeUnknown) {
				t.Fatalf("effect was classified as a pre-dispatch refusal: effects=%d error=%v", effects.Load(), err)
			}
			if errors.Is(failure, context.Canceled) && !errors.Is(err, context.Canceled) {
				t.Fatalf("cancelled result lost its cancellation cause: %v", err)
			}
		})
	}
}

func TestRejectionBeforeHandlerDoesNotClaimAnUnknownEffect(t *testing.T) {
	method, err := frame.NewMethod[string, string](frame.MethodConfig{Name: "mutate", Kind: frame.Command})
	testcheck.NoError(t, err)
	service := connectedService(t, method.Descriptor(), frame.Handler(func(context.Context, frame.Invocation) (value.JSON, error) {
		t.Error("rejected invocation entered the handler")
		return value.JSON{}, nil
	}))
	input, _ := value.EncodeJSON("content")
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := service.Invoke(cancelled, commandInvocation(t, "original-effect", "mutate", input)); !errors.Is(err, context.Canceled) || errors.Is(err, frame.ErrOutcomeUnknown) {
		t.Fatalf("local pre-dispatch cancellation: %v", err)
	}
	var result value.JSON
	err = service.peer.request(t.Context(), wire.Methods.Call, callParams{Handle: service.handle, Member: "undeclared", Input: input}, &result)
	if err == nil || errors.Is(err, frame.ErrOutcomeUnknown) {
		t.Fatalf("framework pre-dispatch rejection: %v", err)
	}
}

func TestStreamCancellationPreservesCategoryAndCause(t *testing.T) {
	for _, category := range []error{context.Canceled, context.DeadlineExceeded} {
		for _, timing := range []struct {
			name   string
			before bool
			wait   bool
		}{
			{name: "before-call", before: true},
			{name: "before-wait", before: true, wait: true},
			{name: "inside-consumer"},
			{name: "inside-wait", wait: true},
		} {
			t.Run(category.Error()+"/"+timing.name, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					cause := errors.New("consumer stopped waiting for the original chunk")
					var selected context.Context
					var trigger, cleanup func()
					if category == context.Canceled {
						var cancel context.CancelCauseFunc
						selected, cancel = context.WithCancelCause(t.Context())
						trigger = func() { cancel(cause) }
						cleanup = func() { cancel(nil) }
					} else {
						duration := time.Second
						if timing.before {
							duration = 0
						}
						selected, cleanup = context.WithTimeoutCause(t.Context(), duration, cause)
						trigger = func() {}
					}
					defer cleanup()
					if timing.before {
						trigger()
					}
					call, wait := t.Context(), t.Context()
					if timing.wait {
						wait = selected
					} else {
						call = selected
					}
					stream := newStreamCall(call)
					called := false
					err := stream.deliver(wait, func(ctx context.Context) error {
						called = true
						trigger()
						<-ctx.Done()
						return nil
					})
					err = stream.finish(err)
					if !errors.Is(err, category) || !errors.Is(err, cause) || !errors.Is(err, frame.ErrOutcomeUnknown) {
						t.Fatalf("chunk rejection lost outcome, cancellation category, or cause: %v", err)
					}
					if called == timing.before {
						t.Fatalf("consumer called=%t before=%t", called, timing.before)
					}
				})
			})
		}
	}
}
