package process

import (
	"bufio"
	"context"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"strconv"
	"sync"

	"github.com/Tangerg/frame/internal/boundedio"
	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
	"github.com/samber/lo"
)

type Problem struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (p *Problem) Error() string { return p.Code + ": " + p.Message }
func (p *Problem) Is(target error) bool {
	if p.Code == wire.Errors.Cancelled {
		return target == context.Canceled || target == frame.ErrOutcomeUnknown
	}
	return p.Code == wire.Errors.Unknown && target == frame.ErrOutcomeUnknown
}

func (p *Problem) valid() bool { return wire.Errors.publishes(p.Code) }

// answer settles one outbound request, independently of its caller's wait.
type answer interface {
	read(result any) error
}

func (m resultMessage) read(result any) error {
	if err := framevalue.DecodeValue(m.Result, result, "process reply"); err != nil {
		return fmt.Errorf("%w: invalid reply: %w", frame.ErrOutcomeUnknown, err)
	}
	return nil
}

func (m failureMessage) read(any) error { return new(m.Error) }

func (m refusalMessage) read(any) error { return new(m.Refusal) }

type lostReply struct{ cause error }

func (r lostReply) read(any) error { return errors.Join(frame.ErrOutcomeUnknown, r.cause) }

type cancelParams struct {
	ID string `json:"id"`
}
type dispatch func(context.Context, string, jsontext.Value) (jsontext.Value, error)

type pendingRequest struct {
	method string
	reply  chan answer
}

type peer struct {
	transport         io.ReadWriteCloser
	handle            dispatch
	ctx               context.Context
	stop              context.CancelCauseFunc
	out               chan []byte
	mu                sync.Mutex
	maxFrame          int
	partialFrameBytes int // Minimum complete size of the frame waiting for more input.
	next              uint64
	lastIn            uint64
	pending           map[uint64]pendingRequest
	running           map[string]context.CancelFunc
	workers           sync.WaitGroup
	once              sync.Once
	closeErr          error
}

func newPeer(maxFrame int, handle dispatch) *peer {
	ctx, stop := context.WithCancelCause(context.Background())
	callQueueCapacity, replyQueueCapacity := wire.MaxInFlight, wire.MaxInFlight
	// Both call directions share this budget; writeLoop holds its active frame outside the queue.
	return &peer{
		handle: handle, ctx: ctx, stop: stop,
		out: make(chan []byte, callQueueCapacity+replyQueueCapacity), maxFrame: maxFrame,
		pending: make(map[uint64]pendingRequest), running: make(map[string]context.CancelFunc),
	}
}

// Prepared service handles already refer to this peer. Its stream cannot
// be replaced, even when the original handshake failed.
func (p *peer) attach(channel io.ReadWriteCloser) error {
	if lo.IsNil(channel) {
		return frame.ErrInvalid
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.transport != nil {
		return frame.ErrClosed
	}
	p.transport = channel
	// The read loop stays in the group until it has admitted its last
	// handler. A waiter cannot see zero between reading and dispatch.
	p.workers.Go(p.writeLoop)
	p.workers.Go(p.readLoop)
	return nil
}

// The owner joins acquisition before shutdown. If opening failed there
// are no loops to interrupt or join.
func (p *peer) shutdown(cause error) error {
	if p.transport == nil {
		return nil
	}
	p.end(cause)
	p.workers.Wait()
	return p.closeErr
}

func (p *peer) end(err error) {
	p.once.Do(func() {
		p.mu.Lock()
		p.stop(err)
		lost := lostReply{cause: context.Cause(p.ctx)}
		for _, request := range p.pending {
			request.reply <- lost
		}
		clear(p.pending)
		p.mu.Unlock()
		p.closeErr = p.transport.Close()
	})
}

var errIncomingFrameTooLarge = fmt.Errorf("process: incoming frame: %w", boundedio.ErrTooLarge)

func (p *peer) reduceFrame(size int64) error {
	p.mu.Lock()
	if size < 1 || size > int64(p.maxFrame) {
		p.mu.Unlock()
		return errors.New("process: invalid negotiated frame limit")
	}
	p.maxFrame = int(size)
	tooLarge := p.partialFrameBytes > p.maxFrame
	p.mu.Unlock()
	if tooLarge {
		p.end(errIncomingFrameTooLarge)
		return errIncomingFrameTooLarge
	}
	return nil
}

func (p *peer) admitFramePrefix(size int, complete bool) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if size > p.maxFrame {
		return false
	}
	p.partialFrameBytes = 0
	if !complete {
		p.partialFrameBytes = size
	}
	return true
}

func (p *peer) sendLocked(message any) error {
	data, err := json.Marshal(message)
	if err != nil {
		return err
	}
	if len(data)+1 > p.maxFrame {
		return &Problem{wire.Errors.Capacity, "frame exceeds limit"}
	}
	if err := p.ctx.Err(); err != nil {
		return context.Cause(p.ctx)
	}
	select {
	case p.out <- append(data, '\n'):
		return nil
	default:
		return &Problem{wire.Errors.Capacity, "output queue full"}
	}
}

func (p *peer) writeLoop() {
	for {
		select {
		case <-p.ctx.Done():
			return
		case data := <-p.out:
			n, err := p.transport.Write(data)
			if err == nil && n != len(data) {
				err = io.ErrShortWrite
			}
			if err != nil {
				p.end(err)
				return
			}
		}
	}
}

func (p *peer) readLoop() {
	reader := bufio.NewReader(p.transport)
	for {
		line, err := boundedio.ReadLineChecked(reader, p.admitFramePrefix)
		if errors.Is(err, boundedio.ErrTooLarge) {
			err = errIncomingFrameTooLarge
		}
		if err == nil {
			var msg incoming
			if msg, err = parseEnvelope(line[:len(line)-1]); err == nil {
				err = msg.deliverTo(p)
			}
		}
		if err != nil {
			p.end(err)
			return
		}
	}
}

var errInvalidEnvelope = errors.New("process: invalid envelope fields")

// incoming is one admitted frame. parseEnvelope settles its variant from the
// members it carries, so delivery never re-derives the kind of message.
type incoming interface {
	deliverTo(*peer) error
}

type (
	incomingRequest struct {
		requestMessage
		number uint64
	}
	incomingCancel struct{ target string }
	incomingReply  struct {
		number uint64
		answer answer
	}
)

func parseEnvelope(raw []byte) (incoming, error) {
	var env envelope
	if err := json.Unmarshal(raw, &env, json.RejectUnknownMembers(true)); err != nil {
		return nil, err
	}
	shapes := currentWire().Shapes
	switch names := env.names(); {
	case shapes["request"].Admits(names):
		msg := requestMessage{ID: env.text(env.ID), Method: env.text(env.Method), Params: env.Params}
		number, ok := requestNumber(msg.ID)
		if !ok || msg.Method == "" || msg.Method == wire.Methods.Cancel || msg.Params.Kind() != '{' {
			return nil, errInvalidEnvelope
		}
		return incomingRequest{requestMessage: msg, number: number}, nil
	case shapes["cancel"].Admits(names):
		var target cancelParams
		if env.text(env.Method) != wire.Methods.Cancel || decodeRequest(env.Params, &target) != nil {
			return nil, errInvalidEnvelope
		}
		if _, ok := requestNumber(target.ID); !ok {
			return nil, errInvalidEnvelope
		}
		return incomingCancel{target: target.ID}, nil
	case shapes["result"].Admits(names):
		number, ok := requestNumber(env.text(env.ID))
		if !ok {
			return nil, errInvalidEnvelope
		}
		return incomingReply{number: number, answer: resultMessage{Result: env.Result}}, nil
	case shapes["failure"].Admits(names):
		var problem Problem
		if err := framevalue.DecodeValue(env.Error, &problem, "failure error"); err != nil {
			return nil, err
		}
		number, ok := requestNumber(env.text(env.ID))
		if !ok || !problem.valid() {
			return nil, errInvalidEnvelope
		}
		return incomingReply{number: number, answer: failureMessage{Error: problem}}, nil
	case shapes["refused"].Admits(names):
		var refusal frame.Refusal
		if err := framevalue.DecodeValue(env.Refusal, &refusal, "refusal"); err != nil {
			return nil, err
		}
		number, ok := requestNumber(env.text(env.ID))
		if !ok || refusal.Validate() != nil {
			return nil, errInvalidEnvelope
		}
		return incomingReply{number: number, answer: refusalMessage{Refusal: refusal}}, nil
	default:
		return nil, errInvalidEnvelope
	}
}

// envelope reads every published member in one pass, so the frame is parsed
// once and its variant is settled from the members it carries. A member sent
// as null is present; unknown and repeated members are refused by the codec.
type envelope struct {
	ID      jsontext.Value `json:"id"`
	Method  jsontext.Value `json:"method"`
	Params  jsontext.Value `json:"params"`
	Result  jsontext.Value `json:"result"`
	Error   jsontext.Value `json:"error"`
	Refusal jsontext.Value `json:"refusal"`
}

func (e envelope) names() []string {
	names := make([]string, 0, 3)
	for _, member := range []struct {
		name  string
		value jsontext.Value
	}{{"id", e.ID}, {"method", e.Method}, {"params", e.Params}, {"result", e.Result}, {"error", e.Error}, {"refusal", e.Refusal}} {
		if member.value != nil {
			names = append(names, member.name)
		}
	}
	return names
}

// text is a string member's value; any other kind reads as empty, which no
// request number or method name admits.
func (envelope) text(member jsontext.Value) string {
	var value string
	if member.Kind() != '"' || json.Unmarshal(member, &value) != nil {
		return ""
	}
	return value
}

func requestNumber(id string) (uint64, bool) {
	n, err := strconv.ParseUint(id, 10, 64)
	return n, err == nil && n != 0 && strconv.FormatUint(n, 10) == id
}

func (c incomingCancel) deliverTo(p *peer) error {
	p.mu.Lock()
	cancel := p.running[c.target]
	p.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	return nil
}

func (r incomingReply) deliverTo(p *peer) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if cause := context.Cause(p.ctx); cause != nil {
		return cause
	}
	if r.number > p.next {
		return errors.New("process: response precedes its request")
	}
	request, ok := p.pending[r.number]
	if !ok {
		return errors.New("process: duplicate or unknown response")
	}
	if _, refused := r.answer.(refusalMessage); refused && request.method != wire.Methods.Call {
		return errInvalidEnvelope
	}
	delete(p.pending, r.number)
	request.reply <- r.answer
	return nil
}

// Request identities must strictly increase.
func (r incomingRequest) deliverTo(p *peer) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if cause := context.Cause(p.ctx); cause != nil {
		return cause
	}
	if r.number <= p.lastIn {
		return errors.New("process: invalid request")
	}
	p.lastIn = r.number
	if len(p.running) >= wire.MaxInFlight {
		return p.sendLocked(failureMessage{ID: r.ID, Error: Problem{wire.Errors.Capacity, "too many active calls"}})
	}
	ctx, cancel := context.WithCancel(p.ctx)
	p.running[r.ID] = cancel
	p.workers.Go(func() { p.respond(ctx, cancel, r) })
	return nil
}

func (p *peer) respond(ctx context.Context, cancel context.CancelFunc, request incomingRequest) {
	defer cancel()
	var reply any = failureMessage{ID: request.ID, Error: unknownProblem()}
	// A handler panic still answers the original request with an unknown
	// outcome, so its call slot is released.
	defer func() {
		_ = recover()
		p.mu.Lock()
		delete(p.running, request.ID)
		sendErr := p.sendLocked(reply)
		p.mu.Unlock()
		if sendErr != nil {
			p.end(sendErr)
		}
	}()
	result, err := p.handle(ctx, request.Method, request.Params)
	if refusal, refused := frame.RefusalOf(err); refused && request.Method == wire.Methods.Call {
		reply = refusalMessage{ID: request.ID, Refusal: *refusal}
		return
	}
	if err != nil {
		reply = failureMessage{ID: request.ID, Error: responseProblem(err)}
		return
	}
	reply = resultMessage{ID: request.ID, Result: result}
}

func unknownProblem() Problem {
	return Problem{wire.Errors.Unknown, "operation did not return a confirmed result"}
}

func responseProblem(err error) Problem {
	if errors.Is(err, context.Canceled) && !errors.Is(err, frame.ErrCallbackPanic) {
		return Problem{wire.Errors.Cancelled, "request cancelled"}
	}
	if errors.Is(err, frame.ErrOutcomeUnknown) {
		return unknownProblem()
	}
	if errors.Is(err, frame.ErrContractMismatch) {
		return *mismatch()
	}
	if established, ok := errors.AsType[*Problem](err); ok && established != nil && established.valid() {
		return *established
	}
	return unknownProblem()
}

func decodeRequest(raw jsontext.Value, out any) error {
	if err := framevalue.DecodeValue(raw, out, "wire"); err != nil {
		return &Problem{wire.Errors.Invalid, "invalid payload"}
	}
	return nil
}

func (p *peer) request(ctx context.Context, method string, params, result any) error {
	if err := ctx.Err(); err != nil {
		return frame.ContextError(ctx)
	}
	data, err := json.Marshal(params)
	if err != nil {
		return err
	}
	reply := make(chan answer, 1)
	p.mu.Lock()
	if err := ctx.Err(); err != nil {
		p.mu.Unlock()
		return frame.ContextError(ctx)
	}
	if len(p.pending) >= wire.MaxInFlight || p.next == ^uint64(0) {
		p.mu.Unlock()
		return &Problem{wire.Errors.Capacity, "request limit reached"}
	}
	number := p.next + 1
	id := strconv.FormatUint(number, 10)
	if err := p.sendLocked(requestMessage{ID: id, Method: method, Params: data}); err != nil {
		p.mu.Unlock()
		return err
	}
	p.next = number
	p.pending[number] = pendingRequest{method: method, reply: reply}
	p.mu.Unlock()
	select {
	case answered := <-reply:
		return answered.read(result)
	case <-ctx.Done():
	}
	p.mu.Lock()
	select {
	case answered := <-reply:
		p.mu.Unlock()
		return answered.read(result)
	default:
	}
	// The caller can stop waiting without releasing the remote workload's slot.
	cancelErr := p.sendLocked(cancelMessage{Method: wire.Methods.Cancel, Params: cancelParams{id}})
	p.mu.Unlock()
	if cancelErr != nil {
		p.end(cancelErr)
	}
	return errors.Join(frame.ErrOutcomeUnknown, frame.ContextError(ctx))
}

func (p *peer) acknowledge(ctx context.Context, method string, params any) error {
	var accepted bool
	if err := p.request(ctx, method, params, &accepted); err != nil {
		return err
	}
	if !accepted {
		return fmt.Errorf("%w: invalid acknowledgement for %s", frame.ErrOutcomeUnknown, method)
	}
	return nil
}
