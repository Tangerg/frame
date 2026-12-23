package duplex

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
	"github.com/Tangerg/frame/sdk/go/wire"
	"github.com/samber/lo"
)

// answer settles one outbound request, independently of its caller's wait: a
// failure, or the result it returned.
type answer struct {
	result  jsontext.Value
	failure error
}

func (a answer) read(result any) error {
	if a.failure != nil {
		return a.failure
	}
	if err := framevalue.DecodeValue(a.result, result, "process reply"); err != nil {
		return fmt.Errorf("%w: invalid reply: %w", frame.ErrOutcomeUnknown, err)
	}
	return nil
}

type cancelParams struct {
	ID string `json:"id"`
}
type dispatch func(context.Context, string, jsontext.Value) (framevalue.JSON, error)

type pendingRequest struct {
	method string
	reply  chan answer
}

const MaxRequestSequence = ^uint64(0)

type Peer struct {
	transport         io.ReadWriteCloser
	handle            dispatch
	ctx               context.Context
	stop              context.CancelCauseFunc
	out               chan []byte
	mu                sync.Mutex
	maxFrame          int
	partialFrameBytes int // Minimum complete size of the frame waiting for more input.
	// A number names a request in each direction; its text belongs to the wire.
	next     uint64
	lastIn   uint64
	pending  map[uint64]pendingRequest
	running  map[uint64]context.CancelFunc
	workers  sync.WaitGroup
	once     sync.Once
	closeErr error
}

func WriteCapacity() int {
	return 2 * spec.MaxInFlight
}

func NewPeer(maxFrame int, handle dispatch) *Peer {
	ctx, stop := context.WithCancelCause(context.Background())
	// Both call directions share this budget; writeLoop holds its active frame outside the queue.
	return &Peer{
		handle: handle, ctx: ctx, stop: stop,
		out: make(chan []byte, WriteCapacity()), maxFrame: maxFrame,
		pending: make(map[uint64]pendingRequest), running: make(map[uint64]context.CancelFunc),
	}
}

// Prepared service handles already refer to this peer. Its stream cannot
// be replaced, even when the original handshake failed.
func (p *Peer) Attach(channel io.ReadWriteCloser) error {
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
func (p *Peer) Shutdown(cause error) error {
	if p.transport == nil {
		return nil
	}
	p.End(cause)
	p.workers.Wait()
	return p.closeErr
}

func (p *Peer) End(err error) {
	p.once.Do(func() {
		p.mu.Lock()
		p.stop(err)
		lost := answer{failure: errors.Join(frame.ErrOutcomeUnknown, context.Cause(p.ctx))}
		for _, request := range p.pending {
			request.reply <- lost
		}
		clear(p.pending)
		p.mu.Unlock()
		p.closeErr = p.transport.Close()
	})
}

var errIncomingFrameTooLarge = fmt.Errorf("process: incoming frame: %w", boundedio.ErrTooLarge)

func (p *Peer) ReduceFrame(size int64) error {
	p.mu.Lock()
	if size < 1 || size > int64(p.maxFrame) {
		p.mu.Unlock()
		return errors.New("process: invalid negotiated frame limit")
	}
	p.maxFrame = int(size)
	tooLarge := p.partialFrameBytes > p.maxFrame
	p.mu.Unlock()
	if tooLarge {
		p.End(errIncomingFrameTooLarge)
		return errIncomingFrameTooLarge
	}
	return nil
}

func (p *Peer) admitFramePrefix(size int, complete bool) bool {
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

func (p *Peer) sendLocked(message any) error {
	data, err := json.Marshal(message)
	if err != nil {
		return err
	}
	if len(data)+1 > p.maxFrame {
		return &wire.Problem{Code: spec.Errors.Capacity, Message: "frame exceeds limit"}
	}
	if err := p.ctx.Err(); err != nil {
		return context.Cause(p.ctx)
	}
	select {
	case p.out <- append(data, boundedio.LineDelimiter):
		return nil
	default:
		return &wire.Problem{Code: spec.Errors.Capacity, Message: "output queue full"}
	}
}

func (p *Peer) writeLoop() {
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
				p.End(err)
				return
			}
		}
	}
}

func (p *Peer) readLoop() {
	reader := bufio.NewReader(p.transport)
	for {
		err := boundedio.BorrowLine(reader, p.admitFramePrefix, func(line []byte) error {
			message, err := parseEnvelope(line)
			if err != nil {
				return err
			}
			return message.deliverTo(p)
		})
		if errors.Is(err, boundedio.ErrTooLarge) {
			err = errIncomingFrameTooLarge
		}
		if err != nil {
			p.End(err)
			return
		}
	}
}

var errInvalidEnvelope = errors.New("process: invalid envelope fields")

// incoming is one admitted frame. parseEnvelope settles its variant from the
// members it carries, so delivery never re-derives the kind of message.
type incoming interface {
	deliverTo(*Peer) error
}

type (
	incomingRequest struct {
		number uint64
		method string
		params jsontext.Value
	}
	incomingCancel struct{ number uint64 }
	incomingReply  struct {
		number uint64
		answer answer
	}
)

// parseEnvelope copies every member it returns, so raw may be reused.
func parseEnvelope(raw []byte) (incoming, error) {
	var env envelope
	if err := json.Unmarshal(raw, &env, json.RejectUnknownMembers(true)); err != nil {
		return nil, err
	}
	shapes := currentWire().Shapes
	switch names := env.names(); {
	case shapes["request"].Admits(names):
		number, ok := requestNumber(env.text(env.ID))
		method := env.text(env.Method)
		if !ok || method == "" || method == spec.Methods.Cancel || env.Params.Kind() != '{' {
			return nil, errInvalidEnvelope
		}
		return incomingRequest{number: number, method: method, params: env.Params}, nil
	case shapes["cancel"].Admits(names):
		var target cancelParams
		if env.text(env.Method) != spec.Methods.Cancel || DecodeRequest(env.Params, &target) != nil {
			return nil, errInvalidEnvelope
		}
		number, ok := requestNumber(target.ID)
		if !ok {
			return nil, errInvalidEnvelope
		}
		return incomingCancel{number: number}, nil
	case shapes["result"].Admits(names):
		number, ok := requestNumber(env.text(env.ID))
		if !ok {
			return nil, errInvalidEnvelope
		}
		return incomingReply{number: number, answer: answer{result: env.Result}}, nil
	case shapes["failure"].Admits(names):
		var problem wire.Problem
		if err := framevalue.DecodeValue(env.Error, &problem, "failure error"); err != nil {
			return nil, err
		}
		number, ok := requestNumber(env.text(env.ID))
		if !ok || !problem.Valid() {
			return nil, errInvalidEnvelope
		}
		return incomingReply{number: number, answer: answer{failure: &problem}}, nil
	case shapes["refused"].Admits(names):
		var refusal frame.Refusal
		if err := framevalue.DecodeValue(env.Refusal, &refusal, "refusal"); err != nil {
			return nil, err
		}
		number, ok := requestNumber(env.text(env.ID))
		if !ok || refusal.Validate() != nil {
			return nil, errInvalidEnvelope
		}
		return incomingReply{number: number, answer: answer{failure: &refusal}}, nil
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
	return n, err == nil && n != 0 && requestText(n) == id
}

func requestText(number uint64) string { return strconv.FormatUint(number, 10) }

func (c incomingCancel) deliverTo(p *Peer) error {
	p.mu.Lock()
	cancel := p.running[c.number]
	p.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	return nil
}

func (r incomingReply) deliverTo(p *Peer) error {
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
	if _, refused := r.answer.failure.(*frame.Refusal); refused && request.method != spec.Methods.Call {
		return errInvalidEnvelope
	}
	delete(p.pending, r.number)
	request.reply <- r.answer
	return nil
}

// Request identities must strictly increase.
func (r incomingRequest) deliverTo(p *Peer) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if cause := context.Cause(p.ctx); cause != nil {
		return cause
	}
	if r.number <= p.lastIn {
		return errors.New("process: invalid request")
	}
	p.lastIn = r.number
	if len(p.running) >= spec.MaxInFlight {
		return p.sendLocked(failureMessage{ID: requestText(r.number), Error: wire.Problem{Code: spec.Errors.Capacity, Message: "too many active calls"}})
	}
	ctx, cancel := context.WithCancel(p.ctx)
	p.running[r.number] = cancel
	p.workers.Go(func() { p.respond(ctx, cancel, r) })
	return nil
}

func (p *Peer) respond(ctx context.Context, cancel context.CancelFunc, request incomingRequest) {
	defer cancel()
	id := requestText(request.number)
	var reply any = failureMessage{ID: id, Error: unknownProblem()}
	// A handler panic still answers the original request with an unknown
	// outcome, so its call slot is released.
	defer func() {
		_ = recover()
		p.mu.Lock()
		delete(p.running, request.number)
		sendErr := p.sendLocked(reply)
		p.mu.Unlock()
		if sendErr != nil {
			p.End(sendErr)
		}
	}()
	result, err := p.handle(ctx, request.method, request.params)
	if refusal, refused := frame.RefusalOf(err); refused && request.method == spec.Methods.Call {
		reply = refusalMessage{ID: id, Refusal: *refusal}
		return
	}
	if err != nil {
		reply = failureMessage{ID: id, Error: ResponseProblem(err)}
		return
	}
	reply = resultMessage{ID: id, Result: result}
}

func unknownProblem() wire.Problem {
	return wire.Problem{Code: spec.Errors.Unknown, Message: "operation did not return a confirmed result"}
}

func ResponseProblem(err error) wire.Problem {
	if errors.Is(err, context.Canceled) && !errors.Is(err, frame.ErrCallbackPanic) {
		return wire.Problem{Code: spec.Errors.Cancelled, Message: "request cancelled"}
	}
	if errors.Is(err, frame.ErrOutcomeUnknown) {
		return unknownProblem()
	}
	if errors.Is(err, frame.ErrContractMismatch) {
		return *Mismatch()
	}
	if established, ok := errors.AsType[*wire.Problem](err); ok && established != nil && established.Valid() {
		return *established
	}
	return unknownProblem()
}

func DecodeRequest(raw jsontext.Value, out any) error {
	if err := framevalue.DecodeValue(raw, out, "wire"); err != nil {
		return &wire.Problem{Code: spec.Errors.Invalid, Message: "invalid payload"}
	}
	return nil
}

func (p *Peer) Request(ctx context.Context, method string, params, result any) error {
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
	if len(p.pending) >= spec.MaxInFlight || p.next == MaxRequestSequence {
		p.mu.Unlock()
		return &wire.Problem{Code: spec.Errors.Capacity, Message: "request limit reached"}
	}
	number := p.next + 1
	id := requestText(number)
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
	cancelErr := p.sendLocked(cancelMessage{Method: spec.Methods.Cancel, Params: cancelParams{id}})
	p.mu.Unlock()
	if cancelErr != nil {
		p.End(cancelErr)
	}
	return errors.Join(frame.ErrOutcomeUnknown, frame.ContextError(ctx))
}

func (p *Peer) Acknowledge(ctx context.Context, method string, params any) error {
	var accepted bool
	if err := p.Request(ctx, method, params, &accepted); err != nil {
		return err
	}
	if !accepted {
		return fmt.Errorf("%w: invalid acknowledgement for %s", frame.ErrOutcomeUnknown, method)
	}
	return nil
}

func (p *Peer) Context() context.Context { return p.ctx }
