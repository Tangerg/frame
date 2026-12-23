package duplex

import (
	"context"
	"crypto/rand"
	"encoding/json/jsontext"
	"sync"

	"github.com/Tangerg/frame/sdk/go"
	framecall "github.com/Tangerg/frame/sdk/go/call"
	"github.com/Tangerg/frame/sdk/go/value"
	"github.com/Tangerg/frame/sdk/go/wire"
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

func Mismatch() *wire.Problem {
	return &wire.Problem{Code: spec.Errors.Contract, Message: "service contract mismatch"}
}

type Deliveries struct {
	mu    sync.Mutex
	sinks map[string]frame.Send[value.JSON]
}

func (d *Deliveries) open(send frame.Send[value.JSON]) (string, func()) {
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

func (d *Deliveries) Receive(ctx context.Context, raw jsontext.Value) (value.JSON, error) {
	var part chunkParams
	if err := DecodeRequest(raw, &part); err != nil {
		return value.JSON{}, err
	}
	d.mu.Lock()
	send := d.sinks[part.Stream]
	d.mu.Unlock()
	if send == nil {
		return value.JSON{}, Mismatch()
	}
	if err := send(ctx, part.Value); err != nil {
		return value.JSON{}, err
	}
	return Acknowledged, nil
}

func RemoteService(p *Peer, handle string, contract frame.Capability, chunks *Deliveries) (frame.Service, error) {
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
		err := p.Request(ctx, spec.Methods.Call, params, &result)
		return result, err
	}}
	return transport.Bind(contract)
}

func DispatchCall(ctx context.Context, conn *Peer, services map[string]frame.Service, raw jsontext.Value) (value.JSON, error) {
	var params callParams
	if err := DecodeRequest(raw, &params); err != nil {
		return value.JSON{}, err
	}
	selected, ok := services[params.Handle]
	if !ok {
		return value.JSON{}, Mismatch()
	}
	invocation, err := params.invocation()
	if err != nil {
		return value.JSON{}, Mismatch()
	}
	if params.Invocation != nil {
		if ctx, err = framecall.WithInvocation(ctx, *params.Invocation); err != nil {
			return value.JSON{}, &wire.Problem{Code: spec.Errors.Invalid, Message: "invalid calling-owner evidence"}
		}
	}
	var result value.JSON
	if params.Stream != nil {
		if !frame.ValidName(*params.Stream) {
			return value.JSON{}, Mismatch()
		}
		result, err = selected.Stream(ctx, invocation, func(ctx context.Context, chunk value.JSON) error {
			return conn.Acknowledge(ctx, spec.Methods.Chunk, chunkParams{*params.Stream, chunk})
		})
	} else {
		result, err = selected.Invoke(ctx, invocation)
	}
	return result, err
}
