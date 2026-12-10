package process

import (
	"context"
	"crypto/rand"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"errors"
	"sync"

	"github.com/Tangerg/frame/sdk/go"
	framecall "github.com/Tangerg/frame/sdk/go/call"
	"github.com/Tangerg/frame/sdk/go/value"
)

type callParams struct {
	Handle     string                `json:"handle"`
	Member     string                `json:"member"`
	Input      value.JSON            `json:"input"`
	CommandID  jsontext.Value        `json:"commandID,omitzero"`
	Stream     *string               `json:"stream,omitzero"`
	Invocation *framecall.Invocation `json:"invocation,omitzero"`
}

func (p callParams) invocation() (frame.Invocation, error) {
	if len(p.CommandID) != 0 {
		var id string
		if p.CommandID.Kind() != '"' || json.Unmarshal(p.CommandID, &id) != nil {
			return frame.Invocation{}, mismatch()
		}
		return frame.NewCommandInvocation(id, p.Member, p.Input)
	}
	return frame.NewQueryInvocation(p.Member, p.Input)
}

type chunkParams struct {
	Stream string     `json:"stream"`
	Value  value.JSON `json:"value"`
}

// boundService is one handle a peer may call: the admitted capability that
// validates every invocation and the implementation behind it.
type boundService struct {
	contract *frame.Capability
	service  frame.Service
}

func mismatch() error { return &Problem{wire.Errors.Contract, "service contract mismatch"} }

type deliveries struct {
	mu    sync.Mutex
	sinks map[string]*sink
}
type sink struct {
	call   *streamCall
	method *frame.Method
	emit   frame.Emit
}

func (d *deliveries) open(call *streamCall, m *frame.Method, emit frame.Emit) (string, func()) {
	token := rand.Text()
	s := &sink{call: call, method: m, emit: emit}
	d.mu.Lock()
	if d.sinks == nil {
		d.sinks = make(map[string]*sink)
	}
	d.sinks[token] = s
	d.mu.Unlock()
	return token, func() {
		d.mu.Lock()
		delete(d.sinks, token)
		d.mu.Unlock()
	}
}
func (d *deliveries) receive(ctx context.Context, raw jsontext.Value) (jsontext.Value, error) {
	var part chunkParams
	if err := decodeRequest(raw, &part); err != nil {
		return nil, err
	}
	d.mu.Lock()
	s := d.sinks[part.Stream]
	d.mu.Unlock()
	if s == nil {
		return nil, mismatch()
	}
	if err := s.call.deliver(ctx, func(delivery context.Context) error {
		if err := s.method.ValidateChunk(part.Value.Bytes()); err != nil {
			return errors.Join(mismatch(), err)
		}
		return s.emit(delivery, part.Value)
	}); err != nil {
		return nil, err
	}
	return jsontext.Value(acknowledged), nil
}

type remote struct {
	peer       *peer
	handle     string
	contract   *frame.Capability
	deliveries *deliveries
}

func (r *remote) Invoke(ctx context.Context, invocation frame.Invocation) (value.JSON, error) {
	return r.invoke(ctx, invocation, nil)
}
func (r *remote) Stream(ctx context.Context, invocation frame.Invocation, emit frame.Emit) (value.JSON, error) {
	if emit == nil {
		return value.JSON{}, frame.ErrInvalid
	}
	return r.invoke(ctx, invocation, emit)
}
func (r *remote) invoke(ctx context.Context, invocation frame.Invocation, emit frame.Emit) (result value.JSON, err error) {
	method, ok := r.contract.Method(invocation.Member())
	if !ok || method.Streaming() != (emit != nil) {
		return value.JSON{}, mismatch()
	}
	if err := method.ValidateInvocation(invocation); err != nil {
		return value.JSON{}, errors.Join(frame.ErrContractMismatch, err)
	}
	params := callParams{Handle: r.handle, Member: invocation.Member(), Input: invocation.Input()}
	if owner, found := framecall.InvocationFrom(ctx); found {
		params.Invocation = &owner
	}
	if invocation.Kind() == frame.Command {
		params.CommandID, err = json.Marshal(invocation.CommandID())
		if err != nil {
			return value.JSON{}, err
		}
	}
	if emit != nil {
		call := newStreamCall(ctx)
		token, closeSink := r.deliveries.open(call, method, emit)
		defer func() {
			closeSink()
			err = call.finish(err)
			if err != nil {
				result = value.JSON{}
			}
		}()
		params.Stream = &token
		ctx = call.ctx
	}
	if err := r.peer.request(ctx, wire.Methods.Call, params, &result); err != nil {
		return result, err
	}
	if err := method.ValidateOutput(result.Bytes()); err != nil {
		return value.JSON{}, errors.Join(frame.ErrOutcomeUnknown, err)
	}
	return result, nil
}

func dispatchCall(ctx context.Context, conn *peer, services map[string]boundService, raw jsontext.Value) (jsontext.Value, error) {
	var params callParams
	if err := decodeRequest(raw, &params); err != nil {
		return nil, err
	}
	selected, ok := services[params.Handle]
	if !ok {
		return nil, mismatch()
	}
	method, ok := selected.contract.Method(params.Member)
	invocation, err := params.invocation()
	if err != nil || !ok || method.ValidateInvocation(invocation) != nil || method.Streaming() != (params.Stream != nil) {
		return nil, mismatch()
	}
	if params.Invocation != nil {
		if ctx, err = framecall.WithInvocation(ctx, *params.Invocation); err != nil {
			return nil, &Problem{wire.Errors.Invalid, "invalid calling-owner evidence"}
		}
	}
	var result value.JSON
	if params.Stream != nil {
		implementation, ok := selected.service.(frame.StreamingService)
		if !ok || !frame.ValidName(*params.Stream) {
			return nil, mismatch()
		}
		result, err = sendStream(ctx, conn, implementation, method, *params.Stream, invocation)
	} else {
		result, err = selected.service.Invoke(ctx, invocation)
	}
	if refusal, refused := frame.RefusalOf(err); refused {
		return nil, refusal
	}
	if err != nil {
		// Other handler errors cannot prove that an admitted effect did not
		// occur. Only the business owner can reconcile an absent result.
		return nil, errors.Join(frame.ErrOutcomeUnknown, err)
	}
	output := result.Bytes()
	if err := method.ValidateOutput(output); err != nil {
		return nil, errors.Join(frame.ErrOutcomeUnknown, err)
	}
	return output, nil
}

func sendStream(ctx context.Context, conn *peer, source frame.StreamingService, method *frame.Method, token string, invocation frame.Invocation) (result value.JSON, err error) {
	call := newStreamCall(ctx)
	defer func() { err = call.finish(err) }()
	return source.Stream(call.ctx, invocation, func(wait context.Context, chunk value.JSON) error {
		return call.deliver(wait, func(delivery context.Context) error {
			if err := method.ValidateChunk(chunk.Bytes()); err != nil {
				return err
			}
			return conn.acknowledge(delivery, wire.Methods.Chunk, chunkParams{token, chunk})
		})
	})
}
