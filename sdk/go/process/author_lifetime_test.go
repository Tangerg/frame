package process

import (
	"context"
	"errors"
	"net"
	"testing"
	"testing/synctest"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go"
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
		if err := <-served; !errors.Is(err, context.Canceled) {
			t.Fatalf("serve lost cancellation: %v", err)
		}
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
	if _, err := lifetime.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	called := false
	s := &server{state: described, life: lifetime, unit: Unit{Prepare: func(context.Context, Setup) (Prepared, error) {
		called = true
		return Prepared{}, nil
	}}}
	if _, err := s.prepare(t.Context(), []byte(`{"imports":{}}`)); !errors.Is(err, frame.ErrClosed) {
		t.Fatalf("retired preparation admitted: %v", err)
	}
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
	if _, err := lifetime.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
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
