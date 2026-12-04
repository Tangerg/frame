package process

import (
	"bufio"
	"context"
	"encoding/json/jsontext"
	"errors"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

func startTestPeers(t *testing.T, client, server *peer) {
	t.Helper()
	client.start()
	server.start()
	t.Cleanup(func() {
		client.end(context.Canceled)
		server.end(context.Canceled)
		<-client.joined
		<-server.joined
	})
}

func TestDuplexStreamingAllowsNestedCallsWithAcknowledgedChunks(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	method, err := frame.NewStreamingMethod[string, string, string](frame.MethodConfig{Name: "read", Kind: frame.Query})
	testcheck.NoError(t, err)
	contract, err := frame.NewCapability("test.stream", method.Descriptor())
	testcheck.NoError(t, err)
	a, b := net.Pipe()
	delivery := &deliveries{}
	left := newPeer(a, wire.MaxFrameBytes, func(ctx context.Context, method string, data jsontext.Value) (jsontext.Value, error) {
		if method == wire.Methods.Chunk {
			return delivery.receive(ctx, data)
		}
		return nil, mismatch()
	})
	var called atomic.Int32
	implementation := testStream{func(ctx context.Context, chunk framevalue.JSON, emit frame.Emit) (framevalue.JSON, error) {
		if err := emit(ctx, chunk); err != nil {
			return framevalue.JSON{}, err
		}
		if called.Load() != 1 {
			t.Error("chunk was acknowledged before its consumer returned")
		}
		return chunk, nil
	}}
	var right *peer
	right = newPeer(b, wire.MaxFrameBytes, func(ctx context.Context, _ string, raw jsontext.Value) (jsontext.Value, error) {
		return dispatchCall(ctx, right, map[string]boundService{"one": {contract, implementation}}, raw)
	})
	left.start()
	right.start()
	defer left.end(context.Canceled)
	defer right.end(context.Canceled)
	svc := &remote{left, "one", contract, delivery}
	in, _ := framevalue.EncodeJSON("value")
	got, err := svc.Stream(ctx, queryInvocation(t, "read", in), func(_ context.Context, value framevalue.JSON) error {
		if value != in {
			t.Error("changed chunk")
		}
		called.Add(1)
		return nil
	})
	if err != nil || got != in {
		t.Fatal(got, err)
	}
}

type testStream struct {
	emit func(context.Context, framevalue.JSON, frame.Emit) (framevalue.JSON, error)
}

func (testStream) Invoke(context.Context, frame.Invocation) (framevalue.JSON, error) {
	return framevalue.JSON{}, mismatch()
}
func (s testStream) Stream(ctx context.Context, invocation frame.Invocation, emit frame.Emit) (framevalue.JSON, error) {
	return s.emit(ctx, invocation.Input(), emit)
}

func TestCancellationTargetsOriginalCall(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	started, finished := make(chan struct{}), make(chan struct{})
	a, b := net.Pipe()
	left := newPeer(a, wire.MaxFrameBytes, nil)
	right := newPeer(b, wire.MaxFrameBytes, func(ctx context.Context, _ string, _ jsontext.Value) (jsontext.Value, error) {
		close(started)
		<-ctx.Done()
		close(finished)
		return nil, context.Cause(ctx)
	})
	left.start()
	right.start()
	defer left.end(context.Canceled)
	defer right.end(context.Canceled)
	go func() { <-started; cancel() }()
	err := left.acknowledge(ctx, "wait", struct{}{})
	if !errors.Is(err, context.Canceled) || !errors.Is(err, frame.ErrOutcomeUnknown) {
		t.Fatal(err)
	}
	select {
	case <-finished:
	case <-time.After(2 * time.Second):
		t.Fatal("original handler not cancelled")
	}
}

func TestPeerExitRetiresAnAbandonedOutboundRequest(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	call, abandon := context.WithCancel(ctx)
	defer abandon()
	local, remote := net.Pipe()
	p := newPeer(local, wire.MaxFrameBytes, nil)
	p.start()
	t.Cleanup(func() {
		remote.Close()
		p.end(frame.ErrClosed)
		<-p.joined
	})
	deadline, _ := ctx.Deadline()
	testcheck.NoError(t, remote.SetReadDeadline(deadline))
	result := make(chan error, 1)
	go func() { result <- p.acknowledge(call, wire.Methods.Activate, struct{}{}) }()
	if _, err := bufio.NewReader(remote).ReadString('\n'); err != nil {
		t.Fatal(err)
	}
	abandon()
	if err := <-result; !errors.Is(err, context.Canceled) || !errors.Is(err, frame.ErrOutcomeUnknown) {
		t.Fatalf("abandoned request lost its uncertain outcome: %v", err)
	}
	p.mu.Lock()
	pending := len(p.pending)
	p.mu.Unlock()
	if pending != 1 {
		t.Fatalf("the still-connected peer retained %d original slots, want 1", pending)
	}
	testcheck.NoError(t, remote.Close())
	select {
	case <-p.joined:
	case <-ctx.Done():
		t.Fatal("the disconnected peer did not join")
	}
	if len(p.pending) != 0 {
		t.Fatalf("the disconnected peer retained %d original slots", len(p.pending))
	}
}

func TestClosedPeerDoesNotAdmitBufferedRequest(t *testing.T) {
	local, remote := net.Pipe()
	defer remote.Close()
	var ran bool
	p := newPeer(local, wire.MaxFrameBytes, func(context.Context, string, jsontext.Value) (jsontext.Value, error) {
		ran = true
		return nil, nil
	})
	p.end(frame.ErrClosed)
	request, err := parseEnvelope([]byte(`{"id":"1","method":"activate","params":{}}`))
	testcheck.NoError(t, err)
	err = request.deliverTo(p)
	p.workers.Wait()
	if !errors.Is(err, frame.ErrClosed) || ran {
		t.Fatalf("closed peer admitted a buffered request: handler ran = %v, error = %v", ran, err)
	}
}

func TestNegotiatedLimitAppliesBeforeTerminator(t *testing.T) {
	a, b := net.Pipe()
	p := newPeer(a, wire.MaxFrameBytes, nil)
	p.start()
	defer b.Close()
	defer p.end(context.Canceled)
	testcheck.NoError(t, p.reduceFrame(32))
	if _, err := b.Write(make([]byte, 32)); err != nil {
		t.Fatal(err)
	}
	select {
	case <-p.done:
	case <-time.After(2 * time.Second):
		t.Fatal("oversized unterminated frame held the session")
	}
}

func TestProtocolDiscriminatorsCannotBeForgedWithNull(t *testing.T) {
	for _, data := range []string{
		`{"id":"1","method":null,"result":true}`,
		`{"id":"1","error":null,"result":true}`,
		`{"id":"1","error":{"code":"invalid_request"}}`,
		`{"method":"cancel","id":null,"params":{"id":"1"}}`,
		`{"id":"1","method":"hello","params":null}`,
		`{"id":"1","result":true,"result":false}`,
		`{"id":"1","result":true,"protocol":{}}`,
		`{"id":"1","result":true}{}`,
		`{"id":"1","result":true`,
	} {
		if _, err := parseEnvelope([]byte(data)); err == nil {
			t.Errorf("admitted %s", data)
		}
	}
	valid, err := parseEnvelope([]byte(`{"id":"1","result":null}`))
	reply, ok := valid.(incomingReply)
	result, isResult := reply.answer.(resultMessage)
	if err != nil || !ok || !isResult || string(result.Result) != "null" {
		t.Fatalf("legitimate null lost: %#v %v", valid, err)
	}
	if _, err := parseEnvelope([]byte(`{"id":"1","error":{"code":"unclassified","message":"forged"}}`)); err == nil {
		t.Error("admitted an unclassified problem code")
	}
}

func TestCloseCannotAcknowledgeAnActiveActivationHook(t *testing.T) {
	started := make(chan struct{})
	unblock := make(chan struct{})
	s := &server{state: prepared, life: frame.NewLifetime(t.Context()), activate: func(context.Context) error {
		close(started)
		<-unblock
		return errors.New("injected activation failure")
	}}
	activation := make(chan error, 1)
	go func() {
		_, err := s.handle(t.Context(), wire.Methods.Activate, jsontext.Value("{}"))
		activation <- err
	}()
	<-started
	if _, err := s.handle(t.Context(), wire.Methods.Call, jsontext.Value("{}")); err == nil {
		t.Fatal("call admitted during activation")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := s.handle(ctx, wire.Methods.Close, jsontext.Value("{}")); err == nil {
		t.Fatal("close acknowledged a live activation")
	}
	close(unblock)
	if err := <-activation; err == nil {
		t.Fatal("failed activation accepted")
	}
}
