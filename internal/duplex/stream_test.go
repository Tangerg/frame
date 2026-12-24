package duplex

import (
	"context"
	"encoding/json/jsontext"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go"
	"github.com/Tangerg/frame/sdk/go/value"
)

const testHandle = "one"

func connectedService(t *testing.T, implementation frame.Implementation) (frame.Service, *Peer) {
	t.Helper()
	contract, err := frame.NewCapability("test.outcome", implementation.Method())
	testcheck.NoError(t, err)
	service, err := frame.Implement(contract, implementation)
	testcheck.NoError(t, err)
	bound := map[string]frame.Service{testHandle: service}
	delivery := &Deliveries{}
	left := NewPeer(spec.MaxFrameBytes, func(ctx context.Context, _ string, raw jsontext.Value) (value.JSON, error) {
		return delivery.Receive(ctx, raw)
	}, silent)
	var right *Peer
	right = NewPeer(spec.MaxFrameBytes, func(ctx context.Context, _ string, raw jsontext.Value) (value.JSON, error) {
		return DispatchCall(ctx, right, bound, raw)
	}, silent)
	startTestPeers(t, left, right)
	client, err := RemoteService(left, testHandle, contract, delivery)
	testcheck.NoError(t, err)
	return client, left
}

func TestStreamFailureCannotBeErasedByProducerSuccess(t *testing.T) {
	method, err := frame.NewStreamingMethod[string, string, string](frame.MethodConfig{Name: "stream", Kind: frame.Query})
	testcheck.NoError(t, err)
	consumerFailure := errors.New("consumer rejected the chunk")
	input, _ := value.EncodeJSON("content")
	invalid, _ := value.EncodeJSON(1)
	for _, failure := range []string{"consumer-error", "consumer-panic", "consumer-error-panic", "invalid-chunk"} {
		t.Run(failure, func(t *testing.T) {
			implementation := method.HandleStream(func(ctx context.Context, invocation frame.Invocation, emit frame.Send[value.JSON]) (value.JSON, error) {
				in := invocation.Input()
				chunk := in
				if failure == "invalid-chunk" {
					chunk = invalid
				}
				_ = emit(ctx, chunk)
				return in, nil
			})
			service, _ := connectedService(t, implementation)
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
	service, _ := connectedService(t, method.HandleStream(func(ctx context.Context, invocation frame.Invocation, emit frame.Send[value.JSON]) (value.JSON, error) {
		in := invocation.Input()
		go func() { defer close(emitted); _ = emit(ctx, in) }()
		<-entered
		return in, nil
	}))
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
	testcheck.Await(t, ctx, emitted, "producer delivery did not join")
}

func TestEscapedEmitterCannotPublishAfterFinalResult(t *testing.T) {
	method, err := frame.NewStreamingMethod[string, string, string](frame.MethodConfig{Name: "stream", Kind: frame.Query})
	testcheck.NoError(t, err)
	emitter := make(chan frame.Send[value.JSON], 1)
	service, _ := connectedService(t, method.HandleStream(func(_ context.Context, invocation frame.Invocation, emit frame.Send[value.JSON]) (value.JSON, error) {
		emitter <- emit
		return invocation.Input(), nil
	}))
	input, _ := value.EncodeJSON("content")
	result, err := service.Stream(t.Context(), queryInvocation(t, "stream", input), func(context.Context, value.JSON) error {
		t.Error("escaped emitter delivered a chunk")
		return nil
	})
	if err != nil || result != input {
		t.Fatal(result, err)
	}
	testcheck.ErrorIs(t, (<-emitter)(t.Context(), input), frame.ErrClosed, "escaped emitter kept delivery authority")
}

func TestRejectionBeforeHandlerDoesNotClaimAnUnknownEffect(t *testing.T) {
	method, err := frame.NewMethod[string, string](frame.MethodConfig{Name: "mutate", Kind: frame.Command})
	testcheck.NoError(t, err)
	service, client := connectedService(t, method.Handle(func(context.Context, frame.Invocation) (value.JSON, error) {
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
	err = client.Request(t.Context(), spec.Methods.Call, callParams{Handle: testHandle, Member: "undeclared", Input: input}, &result)
	if err == nil || errors.Is(err, frame.ErrOutcomeUnknown) || !strings.Contains(err.Error(), "undeclared") {
		t.Fatalf("framework pre-dispatch rejection: %v", err)
	}
}
