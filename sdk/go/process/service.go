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
	contract frame.Capability
	service  frame.Service
}

func mismatch() error { return &Problem{wire.Errors.Contract, "service contract mismatch"} }

type deliveries struct {
	mu    sync.Mutex
	sinks map[string]frame.Send[value.JSON]
}

func (d *deliveries) open(send frame.Send[value.JSON]) (string, func()) {
	token := rand.Text()
	d.mu.Lock()
	if d.sinks == nil {
		d.sinks = make(map[string]frame.Send[value.JSON])
	}
	d.sinks[token] = send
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
	send := d.sinks[part.Stream]
	d.mu.Unlock()
	if send == nil {
		return nil, mismatch()
	}
	if err := send(ctx, part.Value); err != nil {
		return nil, err
	}
	return jsontext.Value(acknowledged), nil
}

type remote struct {
	peer       *peer
	handle     string
	contract   frame.Capability
	deliveries *deliveries
}

func (r *remote) Invoke(ctx context.Context, invocation frame.Invocation) (value.JSON, error) {
	return r.invoke(ctx, invocation, nil)
}

func (r *remote) Stream(ctx context.Context, invocation frame.Invocation, emit frame.Send[value.JSON]) (value.JSON, error) {
	if emit == nil {
		return value.JSON{}, frame.ErrInvalid
	}
	return r.invoke(ctx, invocation, emit)
}

func (r *remote) invoke(ctx context.Context, invocation frame.Invocation, emit frame.Send[value.JSON]) (value.JSON, error) {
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
		id, err := json.Marshal(invocation.CommandID())
		if err != nil {
			return value.JSON{}, err
		}
		params.CommandID = id
	}
	if emit == nil {
		return r.call(ctx, method, params)
	}
	return frame.RunStream(ctx, func(ctx context.Context, send frame.Send[value.JSON]) (value.JSON, error) {
		token, closeSink := r.deliveries.open(send)
		defer closeSink()
		params.Stream = &token
		return r.call(ctx, method, params)
	}, func(ctx context.Context, chunk value.JSON) error {
		if err := method.ValidateChunk(chunk.Bytes()); err != nil {
			return errors.Join(mismatch(), err)
		}
		return emit(ctx, chunk)
	})
}

func (r *remote) call(ctx context.Context, method frame.Method, params callParams) (value.JSON, error) {
	var result value.JSON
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
	if err != nil {
		return nil, frame.HandlerFailure(err)
	}
	output := result.Bytes()
	if err := method.ValidateOutput(output); err != nil {
		return nil, errors.Join(frame.ErrOutcomeUnknown, err)
	}
	return output, nil
}

func sendStream(ctx context.Context, conn *peer, source frame.StreamingService, method frame.Method, token string, invocation frame.Invocation) (value.JSON, error) {
	return frame.RunStream(ctx, func(ctx context.Context, send frame.Send[value.JSON]) (value.JSON, error) {
		return source.Stream(ctx, invocation, send)
	}, func(ctx context.Context, chunk value.JSON) error {
		if err := method.ValidateChunk(chunk.Bytes()); err != nil {
			return err
		}
		return conn.acknowledge(ctx, wire.Methods.Chunk, chunkParams{token, chunk})
	})
}
