package frame

import (
	"context"
	"errors"
	"fmt"

	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

// ErrOutcomeUnknown means the call may have taken effect.
var ErrOutcomeUnknown = errors.New("frame: outcome unknown")

// Send returns after the receiver has accepted the chunk. It is valid only
// during the call it was given to.
type Send[Chunk any] func(context.Context, Chunk) error

type Handler func(context.Context, Invocation) (framevalue.JSON, error)
type StreamHandler func(context.Context, Invocation, Send[framevalue.JSON]) (framevalue.JSON, error)

// Implementation is a Method with the handler that performs it.
type Implementation struct {
	method Method
	call   StreamHandler
}

func (i Implementation) Method() Method { return i.method }

// Handle binds a unary handler. Implement refuses the result if the handler
// is missing or the method streams.
func (m Method) Handle(handler Handler) Implementation {
	if !m.Valid() || m.Streaming() || handler == nil {
		return Implementation{}
	}
	return Implementation{method: m, call: func(ctx context.Context, invocation Invocation, _ Send[framevalue.JSON]) (framevalue.JSON, error) {
		result, err := handler(ctx, invocation)
		return result, handlerFailure(err)
	}}
}

func (m Method) HandleStream(handler StreamHandler) Implementation {
	if !m.Valid() || !m.Streaming() || handler == nil {
		return Implementation{}
	}
	return Implementation{method: m, call: func(ctx context.Context, invocation Invocation, emit Send[framevalue.JSON]) (framevalue.JSON, error) {
		result, err := handler.run(ctx, invocation, emit)
		return result, handlerFailure(err)
	}}
}

// Service is a callable binding of one Capability. Copies share the binding.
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

// Implement requires exactly one implementation per declared method.
func Implement(contract Capability, members ...Implementation) (Service, error) {
	if !contract.Valid() || len(members) != len(contract.methods) {
		return Service{}, fmt.Errorf("%w: capability %s has %d methods, but %d implementations were given", ErrContractMismatch, contract.reference, len(contract.methods), len(members))
	}
	calls := make(map[string]StreamHandler, len(members))
	for _, member := range members {
		if !member.method.Valid() {
			return Service{}, fmt.Errorf("%w: an implementation for capability %s has no handler, or its handler does not fit the method", ErrContractMismatch, contract.reference)
		}
		name := member.method.Name()
		declared, exists := contract.Method(name)
		if !exists || calls[name] != nil || declared.Identity() != member.method.Identity() {
			return Service{}, fmt.Errorf("%w: capability %s declares no such method %s, or it is implemented twice", ErrContractMismatch, contract.reference, name)
		}
		calls[name] = member.call
	}
	return Service{&serviceBinding{contract: contract, call: func(ctx context.Context, invocation Invocation, emit Send[framevalue.JSON]) (framevalue.JSON, error) {
		return calls[invocation.Member()](ctx, invocation, emit)
	}}}, nil
}

// Transport forwards admitted calls. Call receives a nil sender for a unary
// method, and must return ErrOutcomeUnknown for a request it may have
// dispatched. A nonzero MaxInputBytes bounds the payload before schema
// validation.
type Transport struct {
	MaxInputBytes uint32
	Call          StreamHandler
}

func (t Transport) Bind(contract Capability) (Service, error) {
	if !contract.Valid() || t.Call == nil {
		return Service{}, fmt.Errorf("%w: a transport needs a capability and a Call function", ErrInvalid)
	}
	return Service{&serviceBinding{contract: contract, maxInputBytes: t.MaxInputBytes, call: t.Call.run}}, nil
}

func (h StreamHandler) run(ctx context.Context, invocation Invocation, emit Send[framevalue.JSON]) (framevalue.JSON, error) {
	if emit == nil {
		return h(ctx, invocation, nil)
	}
	return RunStream(ctx, func(ctx context.Context, send Send[framevalue.JSON]) (framevalue.JSON, error) {
		return h(ctx, invocation, send)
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

func (s Service) Invoke(ctx context.Context, invocation Invocation) (framevalue.JSON, error) {
	return s.member(invocation.Member()).dispatch(ctx, invocation, nil)
}

func (s Service) Stream(ctx context.Context, invocation Invocation, emit Send[framevalue.JSON]) (framevalue.JSON, error) {
	if emit == nil {
		return framevalue.JSON{}, fmt.Errorf("%w: a stream needs a receiver", ErrInvalid)
	}
	return s.member(invocation.Member()).dispatch(ctx, invocation, emit)
}

func (b boundMethod) dispatch(ctx context.Context, invocation Invocation, emit Send[framevalue.JSON]) (framevalue.JSON, error) {
	method := b.method
	if !method.Valid() {
		return framevalue.JSON{}, fmt.Errorf("%w: the service has no method %s", ErrContractMismatch, invocation.Member())
	}
	if method.Streaming() && emit == nil {
		return framevalue.JSON{}, fmt.Errorf("%w: method %s streams, so the call needs a receiver for its chunks", ErrContractMismatch, method.Name())
	}
	if !method.Streaming() && emit != nil {
		return framevalue.JSON{}, fmt.Errorf("%w: method %s does not stream, so the call cannot have a receiver", ErrContractMismatch, method.Name())
	}
	if err := ContextError(ctx); err != nil {
		return framevalue.JSON{}, err
	}
	if size, limit := len(invocation.Input().String()), b.service.maxInputBytes; limit != 0 && uint64(size) > uint64(limit) {
		return framevalue.JSON{}, fmt.Errorf("%w: the input of method %s has %d bytes; the limit is %d", ErrCapacity, method.Name(), size, limit)
	}
	invocation, err := method.AdmitInvocation(invocation)
	if err != nil {
		return framevalue.JSON{}, err
	}
	if err := ContextError(ctx); err != nil {
		return framevalue.JSON{}, err
	}
	var send Send[framevalue.JSON]
	if emit != nil {
		send = func(ctx context.Context, chunk framevalue.JSON) error {
			if err := method.ValidateChunk(chunk); err != nil {
				return fmt.Errorf("%w: chunk of method %s: %w", ErrContractMismatch, method.Name(), err)
			}
			return emit(ctx, chunk)
		}
	}
	result, err := b.service.call(ctx, invocation, send)
	if err != nil {
		return framevalue.JSON{}, err
	}
	if err := method.ValidateOutput(result); err != nil {
		return framevalue.JSON{}, fmt.Errorf("%w: %w: result of method %s: %w", ErrOutcomeUnknown, ErrContractMismatch, method.Name(), err)
	}
	return result, nil
}
