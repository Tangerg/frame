package process

import (
	"context"
	"encoding/json/jsontext"
	"errors"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go"
	"github.com/Tangerg/frame/sdk/go/value"
)

func TestHandlerPanicReturnsUnknownAndReleasesCallCapacity(t *testing.T) {
	method, err := frame.NewMethod[string, string](frame.MethodConfig{Name: "exit", Kind: frame.Query})
	testcheck.NoError(t, err)
	service := connectedService(t, method.Descriptor(), frame.Handler(func(context.Context, frame.Invocation) (value.JSON, error) {
		panic("handler interrupted")
	}))
	input, err := value.EncodeJSON("content")
	testcheck.NoError(t, err)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	for attempt := range wire.MaxInFlight + 1 {
		_, err := service.Invoke(ctx, queryInvocation(t, method.Name(), input))
		if !errors.Is(err, frame.ErrOutcomeUnknown) || errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("handler panic %d did not return its unknown outcome: %v", attempt, err)
		}
	}
}

func TestStreamConsumerPanicRejectsAnUnconfirmedFinalResult(t *testing.T) {
	method, err := frame.NewStreamingMethod[string, string, string](frame.MethodConfig{Name: "read", Kind: frame.Query})
	testcheck.NoError(t, err)
	contract, err := frame.NewCapability("test.interrupted-stream", method.Descriptor())
	testcheck.NoError(t, err)
	a, b := net.Pipe()
	delivery := &deliveries{}
	left := newPeer(a, wire.MaxFrameBytes, func(ctx context.Context, _ string, raw jsontext.Value) (jsontext.Value, error) {
		return delivery.receive(ctx, raw)
	})
	var right *peer
	right = newPeer(b, wire.MaxFrameBytes, func(ctx context.Context, _ string, raw jsontext.Value) (jsontext.Value, error) {
		var params callParams
		if err := decodeRequest(raw, &params); err != nil {
			return nil, err
		}
		_ = right.acknowledge(ctx, wire.Methods.Chunk, chunkParams{*params.Stream, params.Input})
		return params.Input.Bytes(), nil
	})
	left.start()
	right.start()
	t.Cleanup(func() {
		left.end(context.Canceled)
		right.end(context.Canceled)
		<-left.joined
		<-right.joined
	})
	service := &remote{left, "one", contract, delivery}
	input, err := value.EncodeJSON("content")
	testcheck.NoError(t, err)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	result, err := service.Stream(ctx, queryInvocation(t, method.Name(), input), func(context.Context, value.JSON) error {
		panic("consumer interrupted")
	})
	if result.Validate() == nil || !errors.Is(err, frame.ErrOutcomeUnknown) || errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("consumer panic lost its rejection: result=%s error=%v", result.String(), err)
	}
}

func TestConsumerPanicCauseCannotBecomeAWireCancellation(t *testing.T) {
	a, b := net.Pipe()
	client := newPeer(a, wire.MaxFrameBytes, nil)
	server := newPeer(b, wire.MaxFrameBytes, func(ctx context.Context, _ string, _ jsontext.Value) (jsontext.Value, error) {
		call := newStreamCall(ctx)
		defer call.finish(nil)
		err := call.deliver(ctx, func(context.Context) error { panic(context.Canceled) })
		return nil, err
	})
	client.start()
	server.start()
	t.Cleanup(func() {
		client.end(context.Canceled)
		server.end(context.Canceled)
		<-client.joined
		<-server.joined
	})
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	err := client.acknowledge(ctx, "consume", struct{}{})
	problem, ok := errors.AsType[*Problem](err)
	if !ok || problem.Code != wire.Errors.Unknown || errors.Is(err, context.Canceled) {
		t.Fatalf("local panic cause changed the wire outcome: %v", err)
	}
}

func TestInterruptedReplyAfterDisconnectionReleasesOriginalSlot(t *testing.T) {
	entered, released := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(released) })
	left, right := net.Pipe()
	client := newPeer(left, wire.MaxFrameBytes, nil)
	server := newPeer(right, wire.MaxFrameBytes, func(context.Context, string, jsontext.Value) (jsontext.Value, error) {
		close(entered)
		<-released
		panic("handler interrupted after disconnection")
	})
	client.start()
	server.start()
	t.Cleanup(func() {
		release()
		client.end(context.Canceled)
		server.end(context.Canceled)
		<-client.joined
		<-server.joined
	})
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	result := make(chan error, 1)
	go func() { result <- client.acknowledge(ctx, wire.Methods.Activate, struct{}{}) }()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("request did not enter its handler")
	}
	server.end(context.Canceled)
	release()
	if err := <-result; !errors.Is(err, frame.ErrOutcomeUnknown) {
		t.Fatalf("disconnected invocation lost its unknown outcome: %v", err)
	}
	client.end(context.Canceled)
	select {
	case <-server.joined:
	case <-ctx.Done():
		t.Fatal("interrupted worker prevented the original peer from joining")
	}
	<-client.joined
	if len(server.running) != 0 {
		t.Fatalf("closed peer retained %d request slots", len(server.running))
	}
}
