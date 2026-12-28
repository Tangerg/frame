package duplex

import (
	"context"
	"crypto/rand"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"sync"

	"github.com/Tangerg/frame/sdk/go"
	framecall "github.com/Tangerg/frame/sdk/go/call"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
	"github.com/Tangerg/frame/sdk/go/wire"
)

type callParams struct {
	Handle     string                `json:"handle"`
	Member     string                `json:"member"`
	Input      framevalue.JSON       `json:"input"`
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
	Stream string          `json:"stream"`
	Value  framevalue.JSON `json:"value"`
}

func mismatch(format string, arguments ...any) *wire.Problem {
	return &wire.Problem{Code: spec.Errors.Contract, Message: fmt.Sprintf(format, arguments...)}
}

type Deliveries struct {
	mu    sync.Mutex
	sinks map[string]frame.Send[framevalue.JSON]
}

func (d *Deliveries) open(send frame.Send[framevalue.JSON]) (string, func()) {
	token := rand.Text()
	d.mu.Lock()
	if d.sinks == nil {
		d.sinks = make(map[string]frame.Send[framevalue.JSON])
	}
	d.sinks[token] = send
	d.mu.Unlock()
	return token, func() {
		d.mu.Lock()
		delete(d.sinks, token)
		d.mu.Unlock()
	}
}

func (d *Deliveries) Receive(ctx context.Context, raw jsontext.Value) (framevalue.JSON, error) {
	var part chunkParams
	if err := DecodeRequest(raw, &part); err != nil {
		return framevalue.JSON{}, err
	}
	d.mu.Lock()
	send := d.sinks[part.Stream]
	d.mu.Unlock()
	if send == nil {
		return framevalue.JSON{}, mismatch("no running call receives chunks under this stream token")
	}
	if err := send(ctx, part.Value); err != nil {
		return framevalue.JSON{}, err
	}
	return Acknowledged, nil
}

func RemoteService(p *Peer, handle string, contract frame.Capability, chunks *Deliveries) (frame.Service, error) {
	transport := frame.Transport{Call: func(ctx context.Context, invocation frame.Invocation, emit frame.Send[framevalue.JSON]) (framevalue.JSON, error) {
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
		var result framevalue.JSON
		err := p.Request(ctx, spec.Methods.Call, params, &result)
		return result, err
	}}
	return transport.Bind(contract)
}

func DispatchCall(ctx context.Context, conn *Peer, services map[string]frame.Service, raw jsontext.Value) (framevalue.JSON, error) {
	var params callParams
	if err := DecodeRequest(raw, &params); err != nil {
		return framevalue.JSON{}, err
	}
	selected, ok := services[params.Handle]
	if !ok {
		return framevalue.JSON{}, mismatch("the handle does not belong to a service")
	}
	invocation, err := params.invocation()
	if err != nil {
		return framevalue.JSON{}, mismatch("%v", err)
	}
	if params.Invocation != nil {
		if ctx, err = framecall.WithInvocation(ctx, *params.Invocation); err != nil {
			return framevalue.JSON{}, invalidRequest(err)
		}
	}
	var result framevalue.JSON
	if params.Stream != nil {
		if !frame.ValidName(*params.Stream) {
			return framevalue.JSON{}, mismatch("the stream token is not a valid name")
		}
		result, err = selected.Stream(ctx, invocation, func(ctx context.Context, chunk framevalue.JSON) error {
			return conn.Acknowledge(ctx, spec.Methods.Chunk, chunkParams{*params.Stream, chunk})
		})
	} else {
		result, err = selected.Invoke(ctx, invocation)
	}
	if errors.Is(err, frame.ErrOutcomeUnknown) {
		return framevalue.JSON{}, fmt.Errorf("method %s of %s: %w", invocation.Member(), selected.Capability().Reference(), err)
	}
	return result, err
}
