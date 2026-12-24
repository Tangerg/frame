package duplex

import (
	"bufio"
	"context"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"runtime/debug"
	"strconv"
	"sync"

	"github.com/Tangerg/frame/internal/boundedio"
	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
	"github.com/Tangerg/frame/sdk/go/wire"
	"github.com/samber/lo"
)

type answer struct {
	result  jsontext.Value
	failure error
}

func (a answer) read(result any) error {
	if a.failure != nil {
		return a.failure
	}
	if err := framevalue.DecodeValue(a.result, result, "result"); err != nil {
		return fmt.Errorf("%w: %w", frame.ErrOutcomeUnknown, err)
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
	log               *slog.Logger
	ctx               context.Context
	stop              context.CancelCauseFunc
	out               chan []byte
	mu                sync.Mutex
	maxFrame          int
	partialFrameBytes int
	next              uint64
	lastIn            uint64
	pending           map[uint64]pendingRequest
	running           map[uint64]context.CancelFunc
	workers           sync.WaitGroup
	once              sync.Once
	closeErr          error
}

func WriteCapacity() int {
	return 2 * spec.MaxInFlight
}

// NewPeer writes to log why a request failed, because the answer to an unknown
// outcome does not say it.
func NewPeer(maxFrame int, handle dispatch, log *slog.Logger) *Peer {
	ctx, stop := context.WithCancelCause(context.Background())
	return &Peer{
		handle: handle, log: log, ctx: ctx, stop: stop,
		out: make(chan []byte, WriteCapacity()), maxFrame: maxFrame,
		pending: make(map[uint64]pendingRequest), running: make(map[uint64]context.CancelFunc),
	}
}

func (p *Peer) Attach(channel io.ReadWriteCloser) error {
	if lo.IsNil(channel) {
		return fmt.Errorf("%w: the channel to the process is nil", frame.ErrInvalid)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.transport != nil {
		return fmt.Errorf("%w: a connection takes only one channel", frame.ErrClosed)
	}
	p.transport = channel
	p.workers.Go(p.writeLoop)
	p.workers.Go(p.readLoop)
	return nil
}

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
		lost := answer{failure: fmt.Errorf("%w: the connection ended before the answer: %w", frame.ErrOutcomeUnknown, context.Cause(p.ctx))}
		for _, request := range p.pending {
			request.reply <- lost
		}
		clear(p.pending)
		p.mu.Unlock()
		p.closeErr = p.transport.Close()
	})
}

var errIncomingFrameTooLarge = fmt.Errorf("process: the other side sent a message that is too long: %w", boundedio.ErrTooLarge)

func (p *Peer) ReduceFrame(size int64) error {
	p.mu.Lock()
	if size < 1 || size > int64(p.maxFrame) {
		p.mu.Unlock()
		return fmt.Errorf("process: the other side chose maxFrameBytes %d; it must be between 1 and %d", size, p.maxFrame)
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
		return &wire.Problem{Code: spec.Errors.Capacity, Message: fmt.Sprintf("the message has %d bytes; the limit is %d", len(data)+1, p.maxFrame)}
	}
	if err := p.ctx.Err(); err != nil {
		return context.Cause(p.ctx)
	}
	select {
	case p.out <- append(data, boundedio.LineDelimiter):
		return nil
	default:
		return &wire.Problem{Code: spec.Errors.Capacity, Message: "the other side does not read its messages"}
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

var errInvalidEnvelope = errors.New("process: received something other than a protocol message; a plugin must not print to its standard output")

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

func parseEnvelope(raw []byte) (incoming, error) {
	var env envelope
	if err := json.Unmarshal(raw, &env, json.RejectUnknownMembers(true)); err != nil {
		return nil, fmt.Errorf("%w: %w", errInvalidEnvelope, err)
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
		if err := framevalue.DecodeValue(env.Error, &problem, "error"); err != nil {
			return nil, fmt.Errorf("%w: %w", errInvalidEnvelope, err)
		}
		number, ok := requestNumber(env.text(env.ID))
		if !ok || !problem.Valid() {
			return nil, errInvalidEnvelope
		}
		return incomingReply{number: number, answer: answer{failure: &problem}}, nil
	case shapes["refused"].Admits(names):
		var refusal frame.Refusal
		if err := framevalue.DecodeValue(env.Refusal, &refusal, "refusal"); err != nil {
			return nil, fmt.Errorf("%w: %w", errInvalidEnvelope, err)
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
		return fmt.Errorf("process: the other side answered request %d, which it never received", r.number)
	}
	request, ok := p.pending[r.number]
	if !ok {
		return fmt.Errorf("process: the other side answered request %d twice", r.number)
	}
	if _, refused := r.answer.failure.(*frame.Refusal); refused && request.method != spec.Methods.Call {
		return fmt.Errorf("process: the other side answered %s with a refusal, which only a call can have", request.method)
	}
	delete(p.pending, r.number)
	request.reply <- r.answer
	return nil
}

func (r incomingRequest) deliverTo(p *Peer) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if cause := context.Cause(p.ctx); cause != nil {
		return cause
	}
	if r.number <= p.lastIn {
		return fmt.Errorf("process: the other side sent request %d after request %d", r.number, p.lastIn)
	}
	p.lastIn = r.number
	if len(p.running) >= spec.MaxInFlight {
		return p.sendLocked(failureMessage{ID: requestText(r.number), Error: wire.Problem{Code: spec.Errors.Capacity, Message: fmt.Sprintf("%d requests are already running", spec.MaxInFlight)}})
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
	interrupted := frame.ErrCallbackExited
	defer func() {
		if value := recover(); value != nil {
			interrupted = frame.CallbackPanicError(request.method, value)
		}
		if interrupted != nil {
			p.log.ErrorContext(ctx, "request failed", "method", request.method, "error", interrupted, "stack", string(debug.Stack()))
		}
		p.mu.Lock()
		delete(p.running, request.number)
		sendErr := p.sendLocked(reply)
		p.mu.Unlock()
		if sendErr != nil {
			p.End(sendErr)
		}
	}()
	result, err := p.handle(ctx, request.method, request.params)
	interrupted = nil
	if err == nil {
		reply = resultMessage{ID: id, Result: result}
		return
	}
	if refusal, refused := frame.RefusalOf(err); refused && request.method == spec.Methods.Call {
		reply = refusalMessage{ID: id, Refusal: *refusal}
		return
	}
	problem := ResponseProblem(err)
	if problem.Code == spec.Errors.Unknown {
		p.log.ErrorContext(ctx, "request failed", "method", request.method, "error", err)
	}
	reply = failureMessage{ID: id, Error: problem}
}

func unknownProblem() wire.Problem {
	return wire.Problem{Code: spec.Errors.Unknown, Message: "the request failed and may have taken effect; the log of the side that ran it has the reason"}
}

func ResponseProblem(err error) wire.Problem {
	if errors.Is(err, context.Canceled) && !errors.Is(err, frame.ErrCallbackPanic) {
		return wire.Problem{Code: spec.Errors.Cancelled, Message: "the request was cancelled"}
	}
	if errors.Is(err, frame.ErrOutcomeUnknown) {
		return unknownProblem()
	}
	if errors.Is(err, frame.ErrContractMismatch) {
		return *mismatch("%s", frame.Diagnostic(err))
	}
	if established, ok := errors.AsType[*wire.Problem](err); ok && established != nil && established.Valid() {
		return *established
	}
	return unknownProblem()
}

func DecodeRequest(raw jsontext.Value, out any) error {
	if err := framevalue.DecodeValue(raw, out, "params"); err != nil {
		return invalidRequest(err)
	}
	return nil
}

func invalidRequest(err error) *wire.Problem {
	return &wire.Problem{Code: spec.Errors.Invalid, Message: frame.Diagnostic(err)}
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
		return &wire.Problem{Code: spec.Errors.Capacity, Message: fmt.Sprintf("%d requests are still waiting for an answer", len(p.pending))}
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
	cancelErr := p.sendLocked(cancelMessage{Method: spec.Methods.Cancel, Params: cancelParams{id}})
	p.mu.Unlock()
	if cancelErr != nil {
		p.End(cancelErr)
	}
	return fmt.Errorf("%w: %w", frame.ErrOutcomeUnknown, frame.ContextError(ctx))
}

func (p *Peer) Acknowledge(ctx context.Context, method string, params any) error {
	var accepted bool
	if err := p.Request(ctx, method, params, &accepted); err != nil {
		return err
	}
	if !accepted {
		return fmt.Errorf("%w: the other side answered %s with false", frame.ErrOutcomeUnknown, method)
	}
	return nil
}

func (p *Peer) Context() context.Context { return p.ctx }
