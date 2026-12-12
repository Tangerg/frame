package process

import (
	"bufio"
	"context"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"errors"
	"io"
	"net"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go"
	framecall "github.com/Tangerg/frame/sdk/go/call"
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
	contract, err := frame.NewCapability("test.stream", method)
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
	implementation := testStream{func(ctx context.Context, chunk framevalue.JSON, emit frame.Send[framevalue.JSON]) (framevalue.JSON, error) {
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
	emit func(context.Context, framevalue.JSON, frame.Send[framevalue.JSON]) (framevalue.JSON, error)
}

func (testStream) Invoke(context.Context, frame.Invocation) (framevalue.JSON, error) {
	return framevalue.JSON{}, mismatch()
}
func (s testStream) Stream(ctx context.Context, invocation frame.Invocation, emit frame.Send[framevalue.JSON]) (framevalue.JSON, error) {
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
	testcheck.Await(t, ctx, p.joined, "the disconnected peer did not join")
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
			p := newPeer(observedReads{Conn: a, started: started}, wire.MaxFrameBytes, nil)
			p.start()
			defer func() {
				p.end(context.Canceled)
				<-p.joined
			}()
			testcheck.Await(t, ctx, started, "first read did not start")
			if !scenario.partial {
				testcheck.NoError(t, p.reduceFrame(limit))
			}
			_, err := b.Write(make([]byte, limit))
			testcheck.NoError(t, err)
			if scenario.partial {
				testcheck.Await(t, ctx, started, "partial frame did not wait for more bytes")
				testcheck.ErrorIs(t, p.reduceFrame(limit), frame.ErrCapacity, "already buffered frame exceeds the new limit")
			}
			testcheck.Await(t, ctx, p.done, "oversized unterminated frame held the session")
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
	result, isResult := reply.answer.(resultMessage)
	if err != nil || !ok || !isResult || string(result.Result) != "null" {
		t.Fatalf("legitimate null lost: %#v %v", valid, err)
	}
	_, err = parseEnvelope([]byte(`{"id":"1","error":{"code":"unclassified","message":"forged"}}`))
	testcheck.Error(t, err, "admitted an unclassified problem code")
}

func TestEnvelopeReadsEveryPublishedMember(t *testing.T) {
	var published []string
	for _, variant := range []string{"request", "cancel", "result", "failure"} {
		shape := currentWire().Shapes[variant]
		for _, name := range append(slices.Clone(shape.Required), shape.Optional...) {
			if !slices.Contains(published, name) {
				published = append(published, name)
			}
		}
	}
	var frame envelope
	testcheck.NoError(t, json.Unmarshal([]byte(`{"id":"1","method":"m","params":{},"result":1,"error":{}}`), &frame, json.RejectUnknownMembers(true)))
	read := frame.names()
	slices.Sort(published)
	slices.Sort(read)
	if !slices.Equal(read, published) {
		t.Fatalf("envelope reads %v, published members are %v", read, published)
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
	_, err := s.handle(t.Context(), wire.Methods.Call, jsontext.Value("{}"))
	testcheck.Error(t, err, "call admitted during activation")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = s.handle(ctx, wire.Methods.Close, jsontext.Value("{}"))
	testcheck.Error(t, err, "close acknowledged a live activation")
	close(unblock)
	testcheck.Error(t, <-activation, "failed activation accepted")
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
	p := newPeer(nil, wire.MaxFrameBytes, nil)
	service := &remote{peer: p, handle: "writer", contract: contract}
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
	// The sender accepts any JSON payload; a blocked encoder exercises the gap
	// before admission without depending on scheduler timing or payload size.
	continued := make(chan struct{})
	payload := pausedPayload{started: make(chan struct{}), continueMarshal: continued}
	p := newPeer(nil, wire.MaxFrameBytes, nil)
	finished := make(chan error, 1)
	go func() {
		var result bool
		finished <- p.request(ctx, wire.Methods.Call, payload, &result)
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
	service := connectedService(t, method, frame.Handler(func(context.Context, frame.Invocation) (framevalue.JSON, error) {
		panic("handler interrupted")
	}))
	input, err := framevalue.EncodeJSON("content")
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
	startTestPeers(t, left, right)
	service := &remote{left, "one", contract, delivery}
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
	a, b := net.Pipe()
	client := newPeer(a, wire.MaxFrameBytes, nil)
	server := newPeer(b, wire.MaxFrameBytes, func(ctx context.Context, _ string, _ jsontext.Value) (jsontext.Value, error) {
		_, err := frame.RunStream(ctx, func(ctx context.Context, send frame.Send[string]) (string, error) {
			return "", send(ctx, "chunk")
		}, func(context.Context, string) error { panic(context.Canceled) })
		return nil, err
	})
	startTestPeers(t, client, server)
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
	testcheck.Await(t, ctx, entered, "request did not enter its handler")
	server.end(context.Canceled)
	release()
	testcheck.ErrorIs(t, <-result, frame.ErrOutcomeUnknown, "disconnected invocation lost its unknown outcome")
	client.end(context.Canceled)
	testcheck.Await(t, ctx, server.joined, "interrupted worker prevented the original peer from joining")
	<-client.joined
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

func TestTypedCommandRelayKeepsDecodeFailureUnknown(t *testing.T) {
	method, err := frame.NewTypedMethod[string, relayedReply](frame.MethodConfig{Name: "mutate", Kind: frame.Command})
	testcheck.NoError(t, err)
	var effects atomic.Int32
	service := connectedService(t, method.Method(), frame.Handler(func(context.Context, frame.Invocation) (framevalue.JSON, error) {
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
			service := connectedService(t, method, frame.Handler(func(_ context.Context, invocation frame.Invocation) (framevalue.JSON, error) {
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
			if observed := <-seen; observed != invocation {
				t.Fatal("relay changed original invocation")
			}
			invalid := []jsontext.Value{nil, jsontext.Value(`""`), jsontext.Value(`null`), jsontext.Value(`1`)}
			if kind == frame.Query {
				invalid = invalid[1:]
				invalid = append(invalid, jsontext.Value(`"unexpected"`))
			}
			for _, commandID := range invalid {
				var result framevalue.JSON
				err := service.peer.request(t.Context(), wire.Methods.Call, callParams{Handle: service.handle, Member: method.Name(), Input: input, CommandID: commandID}, &result)
				if err == nil || errors.Is(err, frame.ErrOutcomeUnknown) {
					t.Fatalf("invalid identity reached handler: %s %v", commandID, err)
				}
			}
			select {
			case <-seen:
				t.Fatal("rejected identity reached business code")
			default:
			}
		})
	}
}

// A receiver acts for whoever the caller's evidence names, so the wire must
// deliver that evidence unchanged and refuse malformed evidence before dispatch.
func TestCallingOwnerEvidenceCrossesTheWireUnchanged(t *testing.T) {
	method, err := frame.NewMethod[string, string](frame.MethodConfig{Name: "invoke", Kind: frame.Query})
	testcheck.NoError(t, err)
	type observation struct {
		invocation framecall.Invocation
		found      bool
	}
	seen := make(chan observation, 1)
	service := connectedService(t, method, frame.Handler(func(ctx context.Context, invocation frame.Invocation) (framevalue.JSON, error) {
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
	err = service.peer.request(t.Context(), wire.Methods.Call, callParams{Handle: service.handle, Member: method.Name(), Input: input, Invocation: &forged}, &result)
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
	service := connectedService(t, method, frame.Handler(func(context.Context, frame.Invocation) (framevalue.JSON, error) {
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
	plain := connectedService(t, unary, frame.Handler(func(_ context.Context, invocation frame.Invocation) (framevalue.JSON, error) {
		calls.Add(1)
		return invocation.Input(), nil
	}))
	stream := connectedService(t, streaming, testStream{func(_ context.Context, input framevalue.JSON, _ frame.Send[framevalue.JSON]) (framevalue.JSON, error) {
		calls.Add(1)
		return input, nil
	}})
	for _, tc := range []struct {
		name, token string
		service     *remote
	}{
		{"unary with empty token", "", plain},
		{"stream with whitespace", "two words", stream},
		{"stream over name budget", strings.Repeat("a", frame.MaxNameBytes+1), stream},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := calls.Load()
			params := map[string]string{"handle": tc.service.handle, "member": config.Name, "input": "hello", "stream": tc.token}
			var result framevalue.JSON
			err := tc.service.peer.request(t.Context(), wire.Methods.Call, params, &result)
			problem, ok := errors.AsType[*Problem](err)
			if !ok || problem.Code != wire.Errors.Contract || calls.Load() != before {
				t.Fatalf("invalid stream reached dispatch: calls=%d, result=%s, error=%v", calls.Load(), result, err)
			}
		})
	}
}

func TestWireCommandIdentityRejectsExplicitNullAndPreservesUnicode(t *testing.T) {
	input, _ := framevalue.EncodeJSON("input")
	for _, raw := range []jsontext.Value{jsontext.Value(`null`), jsontext.Value(`""`), jsontext.Value(`false`)} {
		_, err := (callParams{Member: "write", Input: input, CommandID: raw}).invocation()
		testcheck.Error(t, err, "invalid explicit identity admitted")
	}
	identity := "original-𐀀"
	raw, err := json.Marshal(identity)
	testcheck.NoError(t, err)
	invocation, err := (callParams{Member: "write", Input: input, CommandID: raw}).invocation()
	if err != nil || invocation.CommandID() != identity {
		t.Fatal(invocation, err)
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
			local, remote := net.Pipe()
			client := newPeer(local, wire.MaxFrameBytes, nil)
			server := newPeer(remote, wire.MaxFrameBytes, func(context.Context, string, jsontext.Value) (jsontext.Value, error) {
				return reply.body, nil
			})
			startTestPeers(t, client, server)
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			result := struct {
				Ready bool `json:"ready"`
			}{Ready: true}
			err := client.request(ctx, wire.Methods.Prepare, struct{}{}, &result)
			shape, ok := errors.AsType[*framevalue.ShapeError](err)
			if !errors.Is(err, frame.ErrOutcomeUnknown) || !ok || shape.Field != "ready" {
				t.Fatalf("reply failure lost its classification or cause: %v", err)
			}
			if !result.Ready {
				t.Fatal("invalid reply partially replaced the original result")
			}
		})
	}
}

func TestFalseLifecycleAcknowledgementHasUnknownOutcome(t *testing.T) {
	local, remote := net.Pipe()
	client := newPeer(local, wire.MaxFrameBytes, nil)
	server := newPeer(remote, wire.MaxFrameBytes, func(context.Context, string, jsontext.Value) (jsontext.Value, error) {
		return jsontext.Value("false"), nil
	})
	startTestPeers(t, client, server)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	testcheck.ErrorIs(t, client.acknowledge(ctx, wire.Methods.Close, struct{}{}), frame.ErrOutcomeUnknown, "invalid close reply lost its dispatch evidence")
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
			return Prepared{Exports: map[string]frame.Service{"reader": frame.Handler(func(_ context.Context, invocation frame.Invocation) (framevalue.JSON, error) {
				return invocation.Input(), nil
			})}}, nil
		}})
	}()
	client := newPeer(b, wire.MaxFrameBytes, nil)
	client.start()
	t.Cleanup(func() {
		client.end(io.EOF)
		<-client.joined
		testcheck.Check(t, <-served)
	})
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	var actual description
	testcheck.NoError(t, client.request(ctx, wire.Methods.Hello, hello{currentWire().Protocol, int64(wire.MaxFrameBytes)}, &actual))
	testcheck.Equal(t, actual.Exports["reader"], contract.Identity().Digest().String(), "handshake changed the declared contract")
	replacement, err := frame.NewMethod[int, bool](frame.MethodConfig{Name: "read", Kind: frame.Command})
	testcheck.NoError(t, err)
	replacementContract, err := frame.NewCapability("test.capture", replacement)
	testcheck.NoError(t, err)
	exports["reader"] = replacementContract
	testcheck.NoError(t, client.acknowledge(ctx, wire.Methods.Prepare, preparation{Imports: map[string][]offered{}}))
	testcheck.NoError(t, client.acknowledge(ctx, wire.Methods.Activate, struct{}{}))
	input, err := framevalue.EncodeJSON("content")
	testcheck.NoError(t, err)
	service := remote{peer: client, handle: "reader", contract: contract}
	result, err := service.Invoke(ctx, queryInvocation(t, method.Name(), input))
	if err != nil || result != input {
		t.Fatalf("caller replaced the described service: result=%s error=%v", result.String(), err)
	}
}

func TestShapeProjectionCannotChangeParserAdmission(t *testing.T) {
	raw := []byte(`{"id":"1","method":"hello","params":{}}`)
	_, err := parseEnvelope(raw)
	testcheck.NoError(t, err)
	expected := CurrentWireProfile()
	projection := CurrentWireProfile()
	projection.Shapes["request"].Required[0] = "changed"
	projection.Wire.Methods.Hello = "changed"
	projection.Wire.MaxFrameBytes = 1
	_, err = parseEnvelope(raw)
	testcheck.ErrorIs(t, err, nil, "projection changed live admission")
	if !reflect.DeepEqual(CurrentWireProfile(), expected) {
		t.Fatal("projection changed subsequent shape reads")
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
	client := newPeer(local, wire.MaxFrameBytes, nil)
	client.start()
	defer client.end(frame.ErrClosed)
	deadline, _ := ctx.Deadline()
	testcheck.NoError(t, remote.SetDeadline(deadline))
	result := make(chan error, 1)
	go func() { result <- client.acknowledge(ctx, wire.Methods.Activate, struct{}{}) }()
	_, err := bufio.NewReader(remote).ReadString('\n')
	testcheck.NoError(t, err)
	_, err = io.WriteString(remote, `{"id":"1","refusal":{"code":"quota","message":"no seats"}}`+"\n")
	testcheck.NoError(t, err)
	err = testcheck.Await(t, ctx, result, "activation reply")
	if _, refused := frame.RefusalOf(err); refused || !errors.Is(err, frame.ErrOutcomeUnknown) {
		t.Fatalf("activation received a business outcome: %v", err)
	}
	testcheck.Await(t, ctx, client.joined, "invalid reply left the transport open")
}
