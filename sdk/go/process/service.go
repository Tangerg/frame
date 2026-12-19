package process

import (
	"context"
	"crypto/rand"
	"encoding/json/jsontext"
	"sync"

	"github.com/Tangerg/frame/sdk/go"
	framecall "github.com/Tangerg/frame/sdk/go/call"
	"github.com/Tangerg/frame/sdk/go/value"
)

type callParams struct {
	Handle     string                `json:"handle"`
	Member     string                `json:"member"`
	Input      value.JSON            `json:"input"`
	CommandID  *string               `json:"commandID,omitzero"`
	Stream     *string               `json:"stream,omitzero"`
	Invocation *framecall.Invocation `json:"invocation,omitzero"`
}

func (p callParams) invocation() (frame.Invocation, error) {
	if p.CommandID != nil {
		return frame.NewCommandInvocation(*p.CommandID, p.Member, p.Input)
	}
	return frame.NewQueryInvocation(p.Member, p.Input)
}

type chunkParams struct {
	Stream string     `json:"stream"`
	Value  value.JSON `json:"value"`
}

func mismatch() *Problem { return &Problem{wire.Errors.Contract, "service contract mismatch"} }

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

func remoteService(p *peer, handle string, contract frame.Capability, chunks *deliveries) (frame.Service, error) {
	transport := frame.Transport{Call: func(ctx context.Context, invocation frame.Invocation, emit frame.Send[value.JSON]) (value.JSON, error) {
		params := callParams{Handle: handle, Member: invocation.Member(), Input: invocation.Input()}
		if owner, found := framecall.InvocationFrom(ctx); found {
			params.Invocation = &owner
		}
		if invocation.Kind() == frame.Command {
			params.CommandID = new(invocation.CommandID())
		}
		if emit != nil {
			token, closeSink := chunks.open(emit)
			defer closeSink()
			params.Stream = &token
		}
		var result value.JSON
		err := p.request(ctx, wire.Methods.Call, params, &result)
		return result, err
	}}
	return transport.Bind(contract)
}

func dispatchCall(ctx context.Context, conn *peer, services map[string]frame.Service, raw jsontext.Value) (jsontext.Value, error) {
	var params callParams
	if err := decodeRequest(raw, &params); err != nil {
		return nil, err
	}
	selected, ok := services[params.Handle]
	if !ok {
		return nil, mismatch()
	}
	invocation, err := params.invocation()
	if err != nil {
		return nil, mismatch()
	}
	if params.Invocation != nil {
		if ctx, err = framecall.WithInvocation(ctx, *params.Invocation); err != nil {
			return nil, &Problem{wire.Errors.Invalid, "invalid calling-owner evidence"}
		}
	}
	var result value.JSON
	if params.Stream != nil {
		if !frame.ValidName(*params.Stream) {
			return nil, mismatch()
		}
		result, err = selected.Stream(ctx, invocation, func(ctx context.Context, chunk value.JSON) error {
			return conn.acknowledge(ctx, wire.Methods.Chunk, chunkParams{*params.Stream, chunk})
		})
	} else {
		result, err = selected.Invoke(ctx, invocation)
	}
	if err != nil {
		return nil, err
	}
	return result.Bytes(), nil
}
