package frame

import (
	"context"
	"errors"
	"fmt"

	"github.com/Tangerg/frame/sdk/go/value"
)

// Cancellation and transport loss cannot settle an accepted business effect.
var ErrOutcomeUnknown = errors.New("frame: outcome unknown")

// Send returns after the receiver has accepted the chunk. A sender belongs
// to one call, which joins its accepted deliveries before returning.
type Send[Chunk any] func(context.Context, Chunk) error

type Handler func(context.Context, Invocation) (value.JSON, error)
type StreamHandler func(context.Context, Invocation, Send[value.JSON]) (value.JSON, error)

// Implementation binds one handler to the exact method that admits its calls.
type Implementation struct {
	method Method
	call   StreamHandler
}

func (m Implementation) Method() Method { return m.method }

// Handle binds a unary wire handler. Implement rejects a missing or mismatched handler.
func (m Method) Handle(handler Handler) Implementation {
	if !m.Valid() || m.Streaming() || handler == nil {
		return Implementation{}
	}
	return Implementation{method: m, call: func(ctx context.Context, invocation Invocation, _ Send[value.JSON]) (value.JSON, error) {
		result, err := handler(ctx, invocation)
		return result, handlerFailure(err)
	}}
}

func (m Method) HandleStream(handler StreamHandler) Implementation {
	if !m.Valid() || !m.Streaming() || handler == nil {
		return Implementation{}
	}
	return Implementation{method: m, call: func(ctx context.Context, invocation Invocation, emit Send[value.JSON]) (value.JSON, error) {
		result, err := handler.run(ctx, invocation, emit)
		return result, handlerFailure(err)
	}}
}

// Service identifies one binding. A copy shares its authority, while a new
// binding of the same capability never redirects a retained handle.
type Service struct{ binding *serviceBinding }

type serviceBinding struct {
	contract      Capability
	call          StreamHandler
	maxInputBytes uint32
}

func (s Service) Valid() bool { return s.binding != nil }

func (s Service) Capability() Capability {
	if !s.Valid() {
		return Capability{}
	}
	return s.binding.contract
}

func (s Service) Implements(contract Capability) bool {
	return s.Valid() && s.binding.contract.Identity() == contract.Identity()
}

// Implement binds exactly one implementation per declared member.
func Implement(contract Capability, members ...Implementation) (Service, error) {
	if !contract.Valid() || len(members) != len(contract.methods) {
		return Service{}, ErrContractMismatch
	}
	calls := make(map[string]StreamHandler, len(members))
	for _, member := range members {
		if !member.method.Valid() {
			return Service{}, ErrContractMismatch
		}
		name := member.method.Name()
		declared, exists := contract.Method(name)
		if !exists || calls[name] != nil || declared.Identity() != member.method.Identity() {
			return Service{}, fmt.Errorf("%w: member %s", ErrContractMismatch, name)
		}
		calls[name] = member.call
	}
	return Service{&serviceBinding{contract: contract, call: func(ctx context.Context, invocation Invocation, emit Send[value.JSON]) (value.JSON, error) {
		return calls[invocation.Member()](ctx, invocation, emit)
	}}}, nil
}

// Transport forwards admitted calls. Call receives a nil sender for a unary
// method. Only the transport knows whether a failed request was dispatched.
// A nonzero MaxInputBytes bounds the payload before schema validation.
type Transport struct {
	MaxInputBytes uint32
	Call          StreamHandler
}

func (t Transport) Bind(contract Capability) (Service, error) {
	if !contract.Valid() || t.Call == nil {
		return Service{}, ErrInvalid
	}
	return Service{&serviceBinding{contract: contract, maxInputBytes: t.MaxInputBytes, call: t.Call.run}}, nil
}

// Typed producers open their delivery interval before encoding a chunk.
// Wire handlers and transports already produce JSON, so their interval starts here.
func (handler StreamHandler) run(ctx context.Context, invocation Invocation, emit Send[value.JSON]) (value.JSON, error) {
	if emit == nil {
		return handler(ctx, invocation, nil)
	}
	return RunStream(ctx, func(ctx context.Context, send Send[value.JSON]) (value.JSON, error) {
		return handler(ctx, invocation, send)
	}, emit)
}

type boundMethod struct {
	method  Method
	service *serviceBinding
}

func (s Service) member(name string) boundMethod {
	method, _ := s.Capability().Method(name)
	return boundMethod{method, s.binding}
}

func (s Service) Invoke(ctx context.Context, invocation Invocation) (value.JSON, error) {
	return s.member(invocation.Member()).dispatch(ctx, invocation, nil)
}

func (s Service) Stream(ctx context.Context, invocation Invocation, emit Send[value.JSON]) (value.JSON, error) {
	if emit == nil {
		return value.JSON{}, ErrInvalid
	}
	return s.member(invocation.Member()).dispatch(ctx, invocation, emit)
}

func (b boundMethod) dispatch(ctx context.Context, invocation Invocation, emit Send[value.JSON]) (value.JSON, error) {
	method := b.method
	if !method.Valid() || method.Streaming() != (emit != nil) {
		return value.JSON{}, ErrContractMismatch
	}
	if err := ContextError(ctx); err != nil {
		return value.JSON{}, err
	}
	if max := b.service.maxInputBytes; max != 0 && uint64(len(invocation.Input().String())) > uint64(max) {
		return value.JSON{}, fmt.Errorf("%w: input bytes", ErrCapacity)
	}
	invocation, err := method.AdmitInvocation(invocation)
	if err != nil {
		return value.JSON{}, err
	}
	if err := ContextError(ctx); err != nil {
		return value.JSON{}, err
	}
	var send Send[value.JSON]
	if emit != nil {
		send = func(ctx context.Context, chunk value.JSON) error {
			if err := method.ValidateChunk(chunk.Bytes()); err != nil {
				return errors.Join(ErrContractMismatch, err)
			}
			return emit(ctx, chunk)
		}
	}
	result, err := b.service.call(ctx, invocation, send)
	if err != nil {
		return value.JSON{}, err
	}
	if err := method.ValidateOutput(result.Bytes()); err != nil {
		return value.JSON{}, errors.Join(ErrOutcomeUnknown, ErrContractMismatch, err)
	}
	return result, nil
}
