package duplex

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"errors"
	"io"
	"log/slog"
	"net"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go"
	framecall "github.com/Tangerg/frame/sdk/go/call"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
	"github.com/Tangerg/frame/sdk/go/wire"
)

var silent = slog.New(slog.DiscardHandler)

func awaitPeerExit(ctx context.Context, t *testing.T, p *Peer, message string) {
	t.Helper()
	joined := make(chan struct{})
	go func() {
		p.workers.Wait()
		close(joined)
	}()
	testcheck.Await(ctx, t, joined, message)
}

func startTestPeers(t *testing.T, client, server *Peer) {
	t.Helper()
	left, right := net.Pipe()
	testcheck.NoError(t, client.Attach(left))
	testcheck.NoError(t, server.Attach(right))
	t.Cleanup(func() {
		client.End(context.Canceled)
		server.End(context.Canceled)
		client.workers.Wait()
		server.workers.Wait()
	})
}

func TestDuplexStreamingAllowsNestedCallsWithAcknowledgedChunks(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	method, err := frame.NewStreamingMethod[string, string, string](frame.MethodConfig{Name: "read", Kind: frame.Query})
	testcheck.NoError(t, err)
	var called atomic.Int32
	implementation := method.HandleStream(func(ctx context.Context, invocation frame.Invocation, emit frame.Send[framevalue.JSON]) (framevalue.JSON, error) {
		chunk := invocation.Input()
		if err := emit(ctx, chunk); err != nil {
			return framevalue.JSON{}, err
		}
		if called.Load() != 1 {
			t.Error("chunk was acknowledged before its consumer returned")
		}
		return chunk, nil
	})
	svc, _ := connectedService(t, implementation)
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

func TestCancellationTargetsOriginalCall(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	started, finished := make(chan struct{}), make(chan struct{})
	left := NewPeer(spec.MaxFrameBytes, nil, silent)
	right := NewPeer(spec.MaxFrameBytes, func(ctx context.Context, _ string, _ jsontext.Value) (framevalue.JSON, error) {
		close(started)
		<-ctx.Done()
		close(finished)
		return framevalue.JSON{}, context.Cause(ctx)
	}, silent)
	startTestPeers(t, left, right)
	go func() { <-started; cancel() }()
	err := left.Acknowledge(ctx, "wait", struct{}{})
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
	p := NewPeer(spec.MaxFrameBytes, nil, silent)
	testcheck.NoError(t, p.Attach(local))
	t.Cleanup(func() {
		_ = remote.Close()
		testcheck.Check(t, p.Shutdown(frame.ErrClosed))
	})
	deadline, _ := ctx.Deadline()
	testcheck.NoError(t, remote.SetReadDeadline(deadline))
	result := make(chan error, 1)
	go func() { result <- p.Acknowledge(call, spec.Methods.Activate, struct{}{}) }()
	_, err := bufio.NewReader(remote).ReadString('\n')
	testcheck.NoError(t, err)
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
	awaitPeerExit(ctx, t, p, "the disconnected peer did not join")
	if len(p.pending) != 0 {
		t.Fatalf("the disconnected peer retained %d original slots", len(p.pending))
	}
}

func TestClosedPeerDoesNotAdmitBufferedRequest(t *testing.T) {
	local, remote := net.Pipe()
	defer remote.Close()
	var ran bool
	p := NewPeer(spec.MaxFrameBytes, func(context.Context, string, jsontext.Value) (framevalue.JSON, error) {
		ran = true
		return framevalue.JSON{}, nil
	}, silent)
	testcheck.NoError(t, p.Attach(local))
	testcheck.NoError(t, p.Shutdown(frame.ErrClosed))
	request, err := parseEnvelope([]byte(`{"id":"1","method":"activate","params":{}}`))
	testcheck.NoError(t, err)
	err = request.deliverTo(p)
	p.workers.Wait()
	if !errors.Is(err, frame.ErrClosed) || ran {
		t.Fatalf("closed peer admitted a buffered request: handler ran = %v, error = %v", ran, err)
	}
}

func acknowledge(context.Context, string, jsontext.Value) (framevalue.JSON, error) {
	return Acknowledged, nil
}

func activation(number int) incomingRequest {
	return incomingRequest{number: uint64(number), method: spec.Methods.Activate, params: jsontext.Value("{}")}
}

func TestIncomingRequestNumbersMustIncrease(t *testing.T) {
	p := NewPeer(spec.MaxFrameBytes, acknowledge, silent)
	defer p.workers.Wait()
	testcheck.NoError(t, activation(2).deliverTo(p))
	testcheck.Error(t, activation(2).deliverTo(p), "repeated request")
	testcheck.Error(t, activation(1).deliverTo(p), "earlier request")
	testcheck.NoError(t, activation(3).deliverTo(p))
}

func TestShutdownJoinsTheHandlersThatItInterrupts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		local, remote := net.Pipe()
		defer remote.Close()
		resume := make(chan struct{})
		p := NewPeer(spec.MaxFrameBytes, func(context.Context, string, jsontext.Value) (framevalue.JSON, error) {
			<-resume
			return Acknowledged, nil
		}, silent)
		testcheck.NoError(t, p.Attach(local))
		testcheck.NoError(t, activation(1).deliverTo(p))
		closed := make(chan error, 1)
		go func() { closed <- p.Shutdown(frame.ErrClosed) }()
		synctest.Wait()
		testcheck.Equal(t, len(closed), 0, "shutdowns that left a handler behind")
		close(resume)
		testcheck.NoError(t, <-closed)
	})
}

func TestWriteQueueHoldsTheCallsOfBothDirections(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		local, unread := net.Pipe()
		defer unread.Close()
		p := NewPeer(spec.MaxFrameBytes, acknowledge, silent)
		testcheck.NoError(t, p.Attach(local))
		settled := make(chan error, spec.MaxInFlight)
		for call := range spec.MaxInFlight {
			testcheck.NoError(t, activation(call+1).deliverTo(p))
			go func() { settled <- p.Acknowledge(t.Context(), spec.Methods.Activate, struct{}{}) }()
		}
		synctest.Wait()
		testcheck.Equal(t, len(settled), 0, "calls that a full queue ended")
		testcheck.NoError(t, p.Shutdown(frame.ErrClosed))
	})
}

func TestARefusalProvesNothingOnceItsHandlerRan(t *testing.T) {
	for _, refusal := range []struct {
		cause error
		code  string
	}{{frame.ErrClosed, spec.Errors.Closed}, {frame.ErrCapacity, spec.Errors.Capacity}} {
		testcheck.Equal(t, ResponseProblem(AdmissionError(refusal.cause)).Code, refusal.code, "refused admission")
		testcheck.Equal(t, ResponseProblem(refusal.cause).Code, spec.Errors.Unknown, "failed handler")
	}
}

type observedReads struct {
	net.Conn
	started chan struct{}
}

func (c observedReads) Read(data []byte) (int, error) {
	select {
	case c.started <- struct{}{}:
	default:
	}
	return c.Conn.Read(data)
}

func TestNegotiatedLimitAppliesBeforeTerminator(t *testing.T) {
	const limit = 32
	for _, scenario := range []struct {
		name    string
		partial bool
	}{
		{name: "waiting for first bytes"},
		{name: "waiting after partial frame", partial: true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			a, b := net.Pipe()
			defer b.Close()
			deadline, _ := ctx.Deadline()
			testcheck.NoError(t, b.SetWriteDeadline(deadline))
			started := make(chan struct{}, 1)
			p := NewPeer(spec.MaxFrameBytes, nil, silent)
			testcheck.NoError(t, p.Attach(observedReads{Conn: a, started: started}))
			defer p.Shutdown(context.Canceled)
			testcheck.Await(ctx, t, started, "first read did not start")
			if !scenario.partial {
				testcheck.NoError(t, p.ReduceFrame(limit))
			}
			_, err := b.Write(make([]byte, limit))
			testcheck.NoError(t, err)
			if scenario.partial {
				testcheck.Await(ctx, t, started, "partial frame did not wait for more bytes")
				testcheck.ErrorIs(t, p.ReduceFrame(limit), frame.ErrCapacity, "already buffered frame exceeds the new limit")
			}
			awaitPeerExit(ctx, t, p, "oversized unterminated frame held the session")
			testcheck.ErrorIs(t, context.Cause(p.ctx), frame.ErrCapacity, "oversized frame ended the session")
		})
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
	if err != nil || !ok || reply.answer.failure != nil || string(reply.answer.result) != "null" {
		t.Fatalf("legitimate null lost: %#v %v", valid, err)
	}
	_, err = parseEnvelope([]byte(`{"id":"1","error":{"code":"unclassified","message":"forged"}}`))
	testcheck.Error(t, err, "admitted an unclassified problem code")
}

func TestEnvelopeReadsEveryPublishedMember(t *testing.T) {
	var published []string
	for _, shape := range []framevalue.Shape{requestShape, cancelShape, resultShape, failureShape, refusalShape} {
		for _, name := range append(slices.Clone(shape.Required), shape.Optional...) {
			if !slices.Contains(published, name) {
				published = append(published, name)
			}
		}
	}
	var frame envelope
	testcheck.NoError(t, json.Unmarshal([]byte(`{"id":"1","method":"m","params":{},"result":1,"error":{},"refusal":{}}`), &frame, json.RejectUnknownMembers(true)))
	read := frame.names()
	slices.Sort(published)
	slices.Sort(read)
	if !slices.Equal(read, published) {
		t.Fatalf("envelope reads %v, published members are %v", read, published)
	}
}

type admissionObservedContext struct {
	context.Context
	observe func()
}

func (c admissionObservedContext) Err() error {
	err := c.Context.Err()
	c.observe()
	return err
}

func TestCancellationWhileWaitingForAdmissionDoesNotDispatch(t *testing.T) {
	method, err := frame.NewMethod[string, string](frame.MethodConfig{Name: "write", Kind: frame.Command})
	testcheck.NoError(t, err)
	contract, err := frame.NewCapability("test.writer", method)
	testcheck.NoError(t, err)
	input, err := framevalue.EncodeJSON("effect")
	testcheck.NoError(t, err)
	base, cancel := context.WithCancel(t.Context())
	defer cancel()
	observed := make(chan struct{})
	ctx := admissionObservedContext{base, sync.OnceFunc(func() { close(observed) })}
	p := NewPeer(spec.MaxFrameBytes, nil, silent)
	service, err := RemoteService(p, "writer", contract, nil)
	testcheck.NoError(t, err)
	p.mu.Lock()
	finished := make(chan error, 1)
	go func() {
		_, err := service.Invoke(ctx, commandInvocation(t, "original-effect", "write", input))
		finished <- err
	}()
	<-observed
	cancel()
	p.mu.Unlock()
	if err := <-finished; !errors.Is(err, context.Canceled) || errors.Is(err, frame.ErrOutcomeUnknown) {
		t.Fatalf("pre-admission cancellation: %v", err)
	}
	if len(p.out) != 0 || len(p.pending) != 0 || p.next != 0 {
		t.Fatalf("cancelled call consumed admission state: frames=%d pending=%d next=%d", len(p.out), len(p.pending), p.next)
	}
}

type pausedPayload struct {
	started         chan struct{}
	continueMarshal <-chan struct{}
}

func (p pausedPayload) MarshalJSON() ([]byte, error) {
	close(p.started)
	<-p.continueMarshal
	return []byte(`{}`), nil
}

func TestCancellationDuringPayloadEncodingDoesNotDispatch(t *testing.T) {
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	continued := make(chan struct{})
	payload := pausedPayload{started: make(chan struct{}), continueMarshal: continued}
	p := NewPeer(spec.MaxFrameBytes, nil, silent)
	finished := make(chan error, 1)
	go func() {
		var result bool
		finished <- p.Request(ctx, spec.Methods.Call, payload, &result)
	}()
	<-payload.started
	cause := errors.New("caller withdrew the request")
	cancel(cause)
	close(continued)
	if err := <-finished; !errors.Is(err, cause) || errors.Is(err, frame.ErrOutcomeUnknown) {
		t.Fatalf("encoding cancellation: %v", err)
	}
	if len(p.out) != 0 || len(p.pending) != 0 || p.next != 0 {
		t.Fatalf("cancelled encoding consumed admission state: frames=%d pending=%d next=%d", len(p.out), len(p.pending), p.next)
	}
}

func TestHandlerPanicReturnsUnknownAndReleasesCallCapacity(t *testing.T) {
	method, err := frame.NewMethod[string, string](frame.MethodConfig{Name: "exit", Kind: frame.Query})
	testcheck.NoError(t, err)
	service, _ := connectedService(t, method.Handle(func(context.Context, frame.Invocation) (framevalue.JSON, error) {
		panic("handler interrupted")
	}))
	input, err := framevalue.EncodeJSON("content")
	testcheck.NoError(t, err)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	for attempt := range spec.MaxInFlight + 1 {
		_, err := service.Invoke(ctx, queryInvocation(t, method.Name(), input))
		if !errors.Is(err, frame.ErrOutcomeUnknown) || errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("handler panic %d did not return its unknown outcome: %v", attempt, err)
		}
	}
}

func TestInterruptedHandlerLeavesItsStackInTheLog(t *testing.T) {
	for _, test := range []struct {
		name      string
		interrupt func()
		reason    string
	}{
		{"panic", func() { panic("broken handler") }, "broken handler"},
		{"exit", runtime.Goexit, frame.ErrCallbackExited.Error()},
	} {
		t.Run(test.name, func(t *testing.T) {
			var log bytes.Buffer
			client := NewPeer(spec.MaxFrameBytes, nil, silent)
			server := NewPeer(spec.MaxFrameBytes, func(context.Context, string, jsontext.Value) (framevalue.JSON, error) {
				test.interrupt()
				return Acknowledged, nil
			}, slog.New(slog.NewTextHandler(&log, nil)))
			startTestPeers(t, client, server)
			err := client.Acknowledge(t.Context(), spec.Methods.Activate, struct{}{})
			testcheck.ErrorIs(t, err, frame.ErrOutcomeUnknown, "interrupted handler")
			for _, part := range []string{"method=" + spec.Methods.Activate, test.reason, "peer_test.go"} {
				if !strings.Contains(log.String(), part) {
					t.Errorf("the log of the interrupted handler does not contain %q: %s", part, log.String())
				}
			}
			if strings.Contains(err.Error(), "broken handler") {
				t.Fatalf("the panic of a local handler crossed the wire: %v", err)
			}
		})
	}
}

func TestInterruptedStreamConsumerRejectsAnUnconfirmedFinalResult(t *testing.T) {
	for _, test := range []struct {
		name  string
		emit  frame.Send[framevalue.JSON]
		cause error
	}{
		{
			name: "panic", cause: frame.ErrCallbackPanic,
			emit: func(context.Context, framevalue.JSON) error { panic("consumer interrupted") },
		},
		{
			name: "exit", cause: frame.ErrCallbackExited,
			emit: func(context.Context, framevalue.JSON) error { runtime.Goexit(); return nil },
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			testInterruptedStreamConsumer(t, test.emit, test.cause)
		})
	}
}

func testInterruptedStreamConsumer(t *testing.T, emit frame.Send[framevalue.JSON], cause error) {
	t.Helper()
	method, err := frame.NewStreamingMethod[string, string, string](frame.MethodConfig{Name: "read", Kind: frame.Query})
	testcheck.NoError(t, err)
	contract, err := frame.NewCapability("test.interrupted-stream", method)
	testcheck.NoError(t, err)
	delivery := &Deliveries{}
	left := NewPeer(spec.MaxFrameBytes, func(ctx context.Context, _ string, raw jsontext.Value) (framevalue.JSON, error) {
		return delivery.Receive(ctx, raw)
	}, silent)
	var right *Peer
	right = NewPeer(spec.MaxFrameBytes, func(ctx context.Context, _ string, raw jsontext.Value) (framevalue.JSON, error) {
		var params callParams
		if err := DecodeRequest(raw, &params); err != nil {
			return framevalue.JSON{}, err
		}
		_ = right.Acknowledge(ctx, spec.Methods.Chunk, chunkParams{*params.Stream, params.Input})
		return params.Input, nil
	}, silent)
	startTestPeers(t, left, right)
	service, err := RemoteService(left, "one", contract, delivery)
	testcheck.NoError(t, err)
	input, err := framevalue.EncodeJSON("content")
	testcheck.NoError(t, err)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	query := queryInvocation(t, method.Name(), input)
	result, err := service.Stream(ctx, query, emit)
	if result.Validate() == nil || !errors.Is(err, frame.ErrOutcomeUnknown) || !errors.Is(err, cause) || errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("interrupted consumer lost its rejection: result=%s error=%v", result.String(), err)
	}
	result, err = service.Stream(ctx, query, func(context.Context, framevalue.JSON) error { return nil })
	testcheck.NoError(t, err)
	testcheck.Equal(t, result, input, "interrupted consumer left a pending delivery")
}

func TestConsumerPanicCauseCannotBecomeAWireCancellation(t *testing.T) {
	client := NewPeer(spec.MaxFrameBytes, nil, silent)
	server := NewPeer(spec.MaxFrameBytes, func(ctx context.Context, _ string, _ jsontext.Value) (framevalue.JSON, error) {
		_, err := frame.RunStream(ctx, func(ctx context.Context, send frame.Send[string]) (string, error) {
			return "", send(ctx, "chunk")
		}, func(context.Context, string) error { panic(context.Canceled) })
		return framevalue.JSON{}, err
	}, silent)
	startTestPeers(t, client, server)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	err := client.Acknowledge(ctx, "consume", struct{}{})
	problem, ok := errors.AsType[*wire.Problem](err)
	if !ok || problem.Code != spec.Errors.Unknown || errors.Is(err, context.Canceled) {
		t.Fatalf("local panic cause changed the wire outcome: %v", err)
	}
}

func TestInterruptedReplyAfterDisconnectionReleasesOriginalSlot(t *testing.T) {
	entered, released := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(released) })
	client := NewPeer(spec.MaxFrameBytes, nil, silent)
	server := NewPeer(spec.MaxFrameBytes, func(context.Context, string, jsontext.Value) (framevalue.JSON, error) {
		close(entered)
		<-released
		panic("handler interrupted after disconnection")
	}, silent)
	startTestPeers(t, client, server)
	t.Cleanup(release)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	result := make(chan error, 1)
	go func() { result <- client.Acknowledge(ctx, spec.Methods.Activate, struct{}{}) }()
	testcheck.Await(ctx, t, entered, "request did not enter its handler")
	server.End(context.Canceled)
	release()
	testcheck.ErrorIs(t, <-result, frame.ErrOutcomeUnknown, "disconnected invocation lost its unknown outcome")
	client.End(context.Canceled)
	awaitPeerExit(ctx, t, server, "interrupted worker prevented the original peer from joining")
	client.workers.Wait()
	if len(server.running) != 0 {
		t.Fatalf("closed peer retained %d request slots", len(server.running))
	}
}

func queryInvocation(t *testing.T, member string, input framevalue.JSON) frame.Invocation {
	t.Helper()
	invocation, err := frame.NewQueryInvocation(member, input)
	testcheck.NoError(t, err)
	return invocation
}

func commandInvocation(t *testing.T, id, member string, input framevalue.JSON) frame.Invocation {
	t.Helper()
	invocation, err := frame.NewCommandInvocation(id, member, input)
	testcheck.NoError(t, err)
	return invocation
}

var errTypedRelayDecode = errors.New("relayed reply cannot be represented")

type relayedReply string

func (*relayedReply) UnmarshalJSON([]byte) error    { return errTypedRelayDecode }
func (r relayedReply) MarshalJSON() ([]byte, error) { return json.Marshal(string(r)) }
func (relayedReply) JSONSchemaModel() any           { return "" }

func TestTypedInputRejectionSurvivesRelay(t *testing.T) {
	method, err := frame.NewTypedMethod[relayedReply, string](frame.MethodConfig{Name: "mutate", Kind: frame.Command})
	testcheck.NoError(t, err)
	var effects atomic.Int32
	implementation, err := method.ImplementCommand(func(context.Context, string, relayedReply) (string, error) {
		effects.Add(1)
		return "unexpected", nil
	})
	testcheck.NoError(t, err)
	service, _ := connectedService(t, implementation)
	_, err = method.Command(t.Context(), service, "original-command", "input")
	problem, ok := errors.AsType[*wire.Problem](err)
	if effects.Load() != 0 || !ok || problem.Code != spec.Errors.Contract || errors.Is(err, frame.ErrOutcomeUnknown) {
		t.Fatalf("input rejection: effects=%d, error=%v", effects.Load(), err)
	}
}

func TestTypedCommandRelayKeepsDecodeFailureUnknown(t *testing.T) {
	method, err := frame.NewTypedMethod[string, relayedReply](frame.MethodConfig{Name: "mutate", Kind: frame.Command})
	testcheck.NoError(t, err)
	var effects atomic.Int32
	service, _ := connectedService(t, method.Method().Handle(func(context.Context, frame.Invocation) (framevalue.JSON, error) {
		effects.Add(1)
		return framevalue.ParseJSON([]byte(`"completed"`))
	}))
	result, err := method.Command(t.Context(), service, "original-command", "input")
	if effects.Load() != 1 || result != "" || !errors.Is(err, frame.ErrOutcomeUnknown) || !errors.Is(err, errTypedRelayDecode) {
		t.Fatalf("typed relay lost post-dispatch evidence: effects=%d, result=%q, error=%v", effects.Load(), result, err)
	}
}

func TestCommandIdentitySurvivesNeutralRelayAndRejectionsDoNotEnterHandler(t *testing.T) {
	input, err := framevalue.EncodeJSON("original")
	testcheck.NoError(t, err)
	for _, kind := range []frame.MethodKind{frame.Query, frame.Command} {
		t.Run(string(kind), func(t *testing.T) {
			method, err := frame.NewMethod[string, string](frame.MethodConfig{Name: "invoke", Kind: kind})
			testcheck.NoError(t, err)
			seen := make(chan frame.Invocation, 1)
			service, client := connectedService(t, method.Handle(func(_ context.Context, invocation frame.Invocation) (framevalue.JSON, error) {
				seen <- invocation
				return invocation.Input(), nil
			}))
			invocation := queryInvocation(t, method.Name(), input)
			if kind == frame.Command {
				invocation = commandInvocation(t, "original-身份", method.Name(), input)
			}
			reply, err := service.Invoke(t.Context(), invocation)
			if err != nil || reply != input {
				t.Fatalf("relay changed outcome: %s %v", reply.String(), err)
			}
			admitted, err := method.AdmitInvocation(invocation)
			testcheck.NoError(t, err)
			if observed := <-seen; observed != admitted {
				t.Fatal("relay changed original invocation")
			}
			params := map[string]any{"handle": testHandle, "member": method.Name(), "input": input}
			reject := func(code string) {
				t.Helper()
				var result framevalue.JSON
				err := client.Request(t.Context(), spec.Methods.Call, params, &result)
				if problem, ok := errors.AsType[*wire.Problem](err); !ok || problem.Code != code || errors.Is(err, frame.ErrOutcomeUnknown) {
					t.Fatalf("call %v: got %v, want %s", params, err, code)
				}
			}
			if kind == frame.Command {
				reject(spec.Errors.Contract)
			}
			for _, commandID := range []any{nil, 1} {
				params["commandID"] = commandID
				reject(spec.Errors.Invalid)
			}
			params["commandID"] = ""
			reject(spec.Errors.Contract)
			if kind == frame.Query {
				params["commandID"] = "unexpected"
				reject(spec.Errors.Contract)
			}
			select {
			case <-seen:
				t.Fatal("rejected identity reached business code")
			default:
			}
		})
	}
}

func TestCallingOwnerEvidenceCrossesTheWireUnchanged(t *testing.T) {
	method, err := frame.NewMethod[string, string](frame.MethodConfig{Name: "invoke", Kind: frame.Query})
	testcheck.NoError(t, err)
	type observation struct {
		invocation framecall.Invocation
		found      bool
	}
	seen := make(chan observation, 1)
	service, client := connectedService(t, method.Handle(func(ctx context.Context, invocation frame.Invocation) (framevalue.JSON, error) {
		owner, found := framecall.InvocationFrom(ctx)
		seen <- observation{owner, found}
		return invocation.Input(), nil
	}))
	input, err := framevalue.EncodeJSON("original")
	testcheck.NoError(t, err)
	owner := framecall.Invocation{ID: "operation", Origin: "user", Parent: "turn", Target: framecall.Target{Scope: "session", Reference: "会话/1"}}
	ctx, err := framecall.WithInvocation(t.Context(), owner)
	testcheck.NoError(t, err)
	if _, err := service.Invoke(ctx, queryInvocation(t, method.Name(), input)); err != nil {
		t.Fatal(err)
	}
	if observed := <-seen; !observed.found || observed.invocation != owner {
		t.Fatalf("receiver observed %+v, want %+v", observed, owner)
	}
	if _, err := service.Invoke(t.Context(), queryInvocation(t, method.Name(), input)); err != nil {
		t.Fatal(err)
	}
	if observed := <-seen; observed.found {
		t.Fatalf("a call without evidence reached the receiver with %+v", observed.invocation)
	}
	forged := owner
	forged.Parent = forged.ID
	var result framevalue.JSON
	err = client.Request(t.Context(), spec.Methods.Call, callParams{Handle: testHandle, Member: method.Name(), Input: input, Invocation: &forged}, &result)
	if err == nil || errors.Is(err, frame.ErrOutcomeUnknown) {
		t.Fatalf("malformed evidence was not refused before dispatch: %v", err)
	}
	select {
	case <-seen:
		t.Fatal("malformed evidence reached business code")
	default:
	}
}

func TestBusinessRefusalCrossesTheWireAsADefiniteOutcome(t *testing.T) {
	method, err := frame.NewMethod[string, string](frame.MethodConfig{Name: "reserve", Kind: frame.Command})
	testcheck.NoError(t, err)
	refusal := &frame.Refusal{Code: "quota_exhausted", Message: "no seats remain"}
	var answer error
	service, _ := connectedService(t, method.Handle(func(context.Context, frame.Invocation) (framevalue.JSON, error) {
		return framevalue.JSON{}, answer
	}))
	input, err := framevalue.EncodeJSON("seat")
	testcheck.NoError(t, err)
	invoke := func() error {
		_, err := service.Invoke(t.Context(), commandInvocation(t, "reservation", method.Name(), input))
		return err
	}
	answer = refusal
	received, refused := frame.RefusalOf(invoke())
	if !refused || *received != *refusal {
		t.Fatalf("caller received %+v, want definite refusal %+v", received, refusal)
	}
	answer = errors.Join(frame.ErrOutcomeUnknown, refusal)
	if err := invoke(); !errors.Is(err, frame.ErrOutcomeUnknown) {
		t.Fatalf("a refusal joined with an unknown outcome became definite: %v", err)
	}
	answer = errors.Join(refusal, errors.New("transaction not confirmed"))
	if err := invoke(); !errors.Is(err, frame.ErrOutcomeUnknown) {
		t.Fatalf("a refusal hid a second handler failure: %v", err)
	}
	answer = errors.New("store unavailable")
	if err := invoke(); !errors.Is(err, frame.ErrOutcomeUnknown) {
		t.Fatalf("a handler failure became definite: %v", err)
	}
}

func TestTypedCommandHandlerReceivesOriginalIdentity(t *testing.T) {
	member, err := frame.NewTypedMethod[string, string](frame.MethodConfig{Name: "replace", Kind: frame.Command})
	testcheck.NoError(t, err)
	implementation, err := member.ImplementCommand(func(_ context.Context, id, input string) (string, error) {
		testcheck.Equal(t, id, "business-owner", "command identity changed")
		return input, nil
	})
	testcheck.NoError(t, err)
	contract, err := frame.NewCapability("typed.commands", member.Method())
	testcheck.NoError(t, err)
	service, err := frame.Implement(contract, implementation)
	testcheck.NoError(t, err)
	if output, err := member.Command(t.Context(), service, "business-owner", "input"); err != nil || output != "input" {
		t.Fatal(output, err)
	}
	_, err = member.Query(t.Context(), service, "input")
	testcheck.ErrorIs(t, err, frame.ErrContractMismatch, "query invoked command")
	_, err = member.Command(t.Context(), service, "", "input")
	testcheck.ErrorIs(t, err, frame.ErrInvalid, "empty command identity")
}

func TestWireStreamTokenIsAdmittedBeforeDispatch(t *testing.T) {
	config := frame.MethodConfig{Name: "read", Kind: frame.Query}
	unary, err := frame.NewMethod[string, string](config)
	testcheck.NoError(t, err)
	streaming, err := frame.NewStreamingMethod[string, string, string](config)
	testcheck.NoError(t, err)
	var calls atomic.Int32
	_, plain := connectedService(t, unary.Handle(func(_ context.Context, invocation frame.Invocation) (framevalue.JSON, error) {
		calls.Add(1)
		return invocation.Input(), nil
	}))
	_, stream := connectedService(t, streaming.HandleStream(func(_ context.Context, invocation frame.Invocation, _ frame.Send[framevalue.JSON]) (framevalue.JSON, error) {
		calls.Add(1)
		return invocation.Input(), nil
	}))
	for _, tc := range []struct {
		name, token string
		client      *Peer
	}{
		{name: "unary with empty token", token: "", client: plain},
		{name: "stream with whitespace", token: "two words", client: stream},
		{name: "stream over name budget", token: strings.Repeat("a", frame.MaxNameBytes+1), client: stream},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := calls.Load()
			params := map[string]string{"handle": testHandle, "member": config.Name, "input": "hello", "stream": tc.token}
			var result framevalue.JSON
			err := tc.client.Request(t.Context(), spec.Methods.Call, params, &result)
			problem, ok := errors.AsType[*wire.Problem](err)
			if !ok || problem.Code != spec.Errors.Contract || calls.Load() != before {
				t.Fatalf("invalid stream reached dispatch: calls=%d, result=%s, error=%v", calls.Load(), result, err)
			}
		})
	}
}

func TestReplyProjectionFailureRetainsItsOriginalCause(t *testing.T) {
	for _, reply := range []struct {
		name string
		body jsontext.Value
	}{
		{name: "missing member", body: jsontext.Value(`{}`)},
		{name: "null member", body: jsontext.Value(`{"ready":null}`)},
	} {
		t.Run(reply.name, func(t *testing.T) {
			client := NewPeer(spec.MaxFrameBytes, nil, silent)
			server := NewPeer(spec.MaxFrameBytes, func(context.Context, string, jsontext.Value) (framevalue.JSON, error) {
				return framevalue.ParseJSON(reply.body)
			}, silent)
			startTestPeers(t, client, server)
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			result := struct {
				Ready bool `json:"ready"`
			}{Ready: true}
			err := client.Request(ctx, spec.Methods.Prepare, struct{}{}, &result)
			shape, ok := errors.AsType[*framevalue.ShapeError](err)
			if !errors.Is(err, frame.ErrOutcomeUnknown) || !ok || shape.JSONPointer != "/ready" {
				t.Fatalf("reply failure lost its classification or cause: %v", err)
			}
			if !result.Ready {
				t.Fatal("invalid reply partially replaced the original result")
			}
		})
	}
}

func TestFalseLifecycleAcknowledgementHasUnknownOutcome(t *testing.T) {
	client := NewPeer(spec.MaxFrameBytes, nil, silent)
	server := NewPeer(spec.MaxFrameBytes, func(context.Context, string, jsontext.Value) (framevalue.JSON, error) {
		return framevalue.EncodeJSON(false)
	}, silent)
	startTestPeers(t, client, server)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	testcheck.ErrorIs(t, client.Acknowledge(ctx, spec.Methods.Close, struct{}{}), frame.ErrOutcomeUnknown, "invalid close reply lost its dispatch evidence")
}

func TestHandshakeNamesWhatTheDeclarationAndTheProcessDoNotShare(t *testing.T) {
	declare := func(reference string) frame.Capability {
		method, err := frame.NewMethod[string, string](frame.MethodConfig{Name: "read", Kind: frame.Query})
		testcheck.NoError(t, err)
		capability, err := frame.NewCapability(reference, method)
		testcheck.NoError(t, err)
		return capability
	}
	type contracts = map[string]frame.Capability
	reader, writer := declare("test.reader"), declare("test.writer")
	for _, served := range []struct {
		name             string
		unit             frame.UnitID
		exports, imports contracts
		problem          string
	}{
		{name: "another unit", unit: "other", exports: contracts{"documents": reader}, imports: contracts{"settings": reader}, problem: `serves unit "other" instead of unit "unit"`},
		{name: "an export is missing", unit: "unit", exports: nil, imports: contracts{"settings": reader}, problem: `exports ["documents"]`},
		{name: "an export has another contract", unit: "unit", exports: contracts{"documents": writer}, imports: contracts{"settings": reader}, problem: `exports ["documents"]`},
		{name: "an export is not declared", unit: "unit", exports: contracts{"documents": reader, "images": reader}, imports: contracts{"settings": reader}, problem: `exports ["images"]`},
		{name: "an import is missing", unit: "unit", exports: contracts{"documents": reader}, imports: nil, problem: `imports ["settings"]`},
	} {
		t.Run(served.name, func(t *testing.T) {
			client := NewPeer(spec.MaxFrameBytes, nil, silent)
			server := NewPeer(spec.MaxFrameBytes, func(context.Context, string, jsontext.Value) (framevalue.JSON, error) {
				return Describe(int64(spec.MaxFrameBytes), served.unit, served.exports, served.imports)
			}, silent)
			startTestPeers(t, client, server)
			handshake := NewHandshake("unit", spec.MaxFrameBytes)
			handshake.Export("documents", reader)
			handshake.Import("settings", reader, 0)
			err := handshake.Negotiate(t.Context(), client)
			if !errors.Is(err, frame.ErrContractMismatch) || !strings.Contains(err.Error(), served.problem) {
				t.Fatalf("Negotiate returned %v; want a contract mismatch with %s", err, served.problem)
			}
		})
	}
}

func TestHandshakeIdentifiesNestedMemberTypes(t *testing.T) {
	type textMessage = struct {
		Values map[string]string `json:"values"`
	}
	type listMessage = struct {
		Values map[string][]string `json:"values"`
	}
	text := wireProfileFor[struct {
		Payload textMessage `json:"payload"`
	}]()
	list := wireProfileFor[struct {
		Payload listMessage `json:"payload"`
	}]()
	if !reflect.DeepEqual(text.Shapes, list.Shapes) {
		t.Fatal("fixture must preserve published member names")
	}
	if text.MessageSchema == list.MessageSchema || text.Protocol == list.Protocol {
		t.Fatal("hello admitted incompatible nested payload types")
	}
}

func TestAcknowledgementCannotReportABusinessRefusal(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	local, remote := net.Pipe()
	defer remote.Close()
	client := NewPeer(spec.MaxFrameBytes, nil, silent)
	testcheck.NoError(t, client.Attach(local))
	defer client.End(frame.ErrClosed)
	deadline, _ := ctx.Deadline()
	testcheck.NoError(t, remote.SetDeadline(deadline))
	result := make(chan error, 1)
	go func() { result <- client.Acknowledge(ctx, spec.Methods.Activate, struct{}{}) }()
	_, err := bufio.NewReader(remote).ReadString('\n')
	testcheck.NoError(t, err)
	_, err = io.WriteString(remote, `{"id":"1","refusal":{"code":"quota","message":"no seats"}}`+"\n")
	testcheck.NoError(t, err)
	err = testcheck.Await(ctx, t, result, "activation reply")
	if _, refused := frame.RefusalOf(err); refused || !errors.Is(err, frame.ErrOutcomeUnknown) {
		t.Fatalf("activation received a business outcome: %v", err)
	}
	awaitPeerExit(ctx, t, client, "invalid reply left the transport open")
}
