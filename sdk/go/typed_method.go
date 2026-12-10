package frame

import (
	"context"
	"errors"
	"fmt"
	"reflect"

	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

// Keeping the Go types with their descriptor prevents a handler from being
// registered under a schema derived from different input or output types.
type TypedMethod[Input, Output any] struct{ method *Method }

func NewTypedMethod[Input, Output any](config MethodConfig) (TypedMethod[Input, Output], error) {
	method, err := deriveMethod[Input, Output](config, nil)
	return TypedMethod[Input, Output]{method}, err
}

// BindTypedMethod adopts a unary method its contract owner already admitted.
// The descriptor keeps the wire identity; the Go codecs only have to admit it.
func BindTypedMethod[Input, Output any](method *Method) (TypedMethod[Input, Output], error) {
	if method == nil || method.Streaming() {
		return TypedMethod[Input, Output]{}, ErrContractMismatch
	}
	if err := admitCodecs(method.Name(), reflect.TypeFor[Input](), reflect.TypeFor[Output]()); err != nil {
		return TypedMethod[Input, Output]{}, err
	}
	return TypedMethod[Input, Output]{new(*method)}, nil
}

func admitCodecs(name string, types ...reflect.Type) error {
	for _, codec := range types {
		if err := framevalue.ValidateType(codec); err != nil {
			return fmt.Errorf("frame: %s codec %s: %w", name, codec, err)
		}
	}
	return nil
}

func (m TypedMethod[Input, Output]) Descriptor() MethodDescriptor { return m.method.Descriptor() }
func (m TypedMethod[Input, Output]) Method() *Method              { return new(*m.method) }

type StreamHandler func(context.Context, Invocation, Emit) (framevalue.JSON, error)

type Implementation struct {
	method *Method
	invoke Handler
	stream StreamHandler
}

// Method is the member this implementation serves, so a host can compose one
// service from implementations of several owners.
func (m Implementation) Method() *Method { return m.method }

// Handle binds a wire-level handler to this exact method. Implement checks
// the complete capability and validates each invocation and successful reply.
func (m *Method) Handle(handler Handler) Implementation {
	return Implementation{method: m, invoke: handler}
}

// HandleStream binds a wire-level handler to this exact streaming method.
func (m *Method) HandleStream(handler StreamHandler) Implementation {
	return Implementation{method: m, stream: handler}
}

func (m TypedMethod[Input, Output]) ImplementQuery(handler func(context.Context, Input) (Output, error)) (Implementation, error) {
	if handler == nil {
		return Implementation{}, ErrInvalid
	}
	return m.implement(Query, func(ctx context.Context, _ string, input Input) (Output, error) {
		return handler(ctx, input)
	})
}

func (m TypedMethod[Input, Output]) ImplementCommand(handler func(context.Context, string, Input) (Output, error)) (Implementation, error) {
	return m.implement(Command, handler)
}

func (m TypedMethod[Input, Output]) implement(kind MethodKind, handler func(context.Context, string, Input) (Output, error)) (Implementation, error) {
	if m.method == nil || handler == nil {
		return Implementation{}, ErrInvalid
	}
	if m.method.Kind() != kind {
		return Implementation{}, ErrContractMismatch
	}
	return m.ImplementInvocation(func(ctx context.Context, invocation Invocation, input Input) (Output, error) {
		return handler(ctx, invocation.CommandID(), input)
	})
}

// ImplementInvocation also hands the handler its admitted invocation, for an
// owner that retains outcomes against the exact admitted input bytes.
func (m TypedMethod[Input, Output]) ImplementInvocation(handler func(context.Context, Invocation, Input) (Output, error)) (Implementation, error) {
	if m.method == nil || handler == nil {
		return Implementation{}, ErrInvalid
	}
	return m.method.Handle(func(ctx context.Context, invocation Invocation) (framevalue.JSON, error) {
		input, err := decodeInput[Input](ctx, m.method, invocation)
		if err != nil {
			return framevalue.JSON{}, err
		}
		return settle(handler(ctx, invocation, input))
	}), nil
}

func decodeInput[Input any](ctx context.Context, method *Method, invocation Invocation) (Input, error) {
	var input Input
	if err := framevalue.DecodeValue(invocation.Input().Bytes(), &input, method.Name()); err != nil {
		return input, err
	}
	return input, ContextError(ctx)
}

// Only a refusal proves that no effect happened; every other handler failure
// leaves the outcome unknown.
func settle[Output any](output Output, err error) (framevalue.JSON, error) {
	if refusal, refused := RefusalOf(err); refused {
		return framevalue.JSON{}, refusal
	}
	if err != nil {
		return framevalue.JSON{}, errors.Join(ErrOutcomeUnknown, err)
	}
	encoded, err := framevalue.EncodeJSON(output)
	if err != nil {
		return framevalue.JSON{}, errors.Join(ErrOutcomeUnknown, err)
	}
	return encoded, nil
}

func (m TypedMethod[Input, Output]) Query(ctx context.Context, service Service, input Input) (Output, error) {
	return m.call(ctx, service, input, NewQueryInvocation)
}

func (m TypedMethod[Input, Output]) Command(ctx context.Context, service Service, commandID string, input Input) (Output, error) {
	return m.call(ctx, service, input, commandInvocationOf(commandID))
}

type invocationOf func(string, framevalue.JSON) (Invocation, error)

func commandInvocationOf(commandID string) invocationOf {
	return func(member string, raw framevalue.JSON) (Invocation, error) {
		return NewCommandInvocation(commandID, member, raw)
	}
}

func (m TypedMethod[Input, Output]) call(ctx context.Context, service Service, input Input, of invocationOf) (Output, error) {
	var output Output
	invocation, err := prepareInvocation(ctx, m.method, input, of)
	if err != nil {
		return output, err
	}
	reply, err := service.Invoke(ctx, invocation)
	if err != nil {
		return output, err
	}
	return decodeOutput[Output](m.method, reply)
}

func prepareInvocation[Input any](ctx context.Context, method *Method, input Input, of invocationOf) (Invocation, error) {
	if method == nil {
		return Invocation{}, ErrInvalid
	}
	if err := ContextError(ctx); err != nil {
		return Invocation{}, err
	}
	raw, err := framevalue.EncodeJSON(input)
	if err != nil {
		return Invocation{}, err
	}
	invocation, err := of(method.Name(), raw)
	if err != nil {
		return Invocation{}, errors.Join(ErrInvalid, err)
	}
	if err := method.ValidateInvocation(invocation); err != nil {
		return Invocation{}, errors.Join(ErrContractMismatch, err)
	}
	return invocation, ContextError(ctx)
}

func decodeOutput[Output any](method *Method, reply framevalue.JSON) (Output, error) {
	var output Output
	document := reply.Bytes()
	if err := method.ValidateOutput(document); err != nil {
		return output, errors.Join(ErrOutcomeUnknown, err)
	}
	if err := framevalue.DecodeValue(document, &output, method.Name()); err != nil {
		return output, errors.Join(ErrOutcomeUnknown, err)
	}
	return output, nil
}

// Implement builds a service for every member of the admitted capability. A
// capability with streaming members yields a StreamingService.
func Implement(contract *Capability, members ...Implementation) (Service, error) {
	if contract == nil || contract.Identity().Validate() != nil || len(members) != len(contract.methods) {
		return nil, ErrContractMismatch
	}
	methods := make(map[string]Implementation, len(members))
	for _, member := range members {
		if member.method == nil || (member.invoke == nil) == (member.stream == nil) {
			return nil, ErrInvalid
		}
		name := member.method.Name()
		declared, exists := contract.Method(name)
		if !exists || declared.Streaming() != (member.stream != nil) || methods[name].method != nil || declared.Identity() != member.method.Identity() {
			return nil, fmt.Errorf("%w: member %s", ErrContractMismatch, name)
		}
		methods[name] = member
	}
	return implemented(methods), nil
}

type implemented map[string]Implementation

func (s implemented) member(ctx context.Context, invocation Invocation, streaming bool) (Implementation, error) {
	m, ok := s[invocation.Member()]
	if !ok || (m.stream != nil) != streaming {
		return Implementation{}, ErrContractMismatch
	}
	if err := m.method.ValidateInvocation(invocation); err != nil {
		return Implementation{}, errors.Join(ErrContractMismatch, err)
	}
	return m, ContextError(ctx)
}

func (s implemented) Invoke(ctx context.Context, invocation Invocation) (framevalue.JSON, error) {
	m, err := s.member(ctx, invocation, false)
	if err != nil {
		return framevalue.JSON{}, err
	}
	return m.reply(m.invoke(ctx, invocation))
}

func (s implemented) Stream(ctx context.Context, invocation Invocation, emit Emit) (framevalue.JSON, error) {
	if emit == nil {
		return framevalue.JSON{}, ErrInvalid
	}
	m, err := s.member(ctx, invocation, true)
	if err != nil {
		return framevalue.JSON{}, err
	}
	return m.reply(m.stream(ctx, invocation, func(ctx context.Context, chunk framevalue.JSON) error {
		if err := m.method.ValidateChunk(chunk.Bytes()); err != nil {
			return errors.Join(ErrContractMismatch, err)
		}
		return emit(ctx, chunk)
	}))
}

func (m Implementation) reply(value framevalue.JSON, err error) (framevalue.JSON, error) {
	if err != nil {
		return framevalue.JSON{}, err
	}
	if err = m.method.ValidateOutput(value.Bytes()); err != nil {
		return framevalue.JSON{}, errors.Join(ErrOutcomeUnknown, err)
	}
	return value, nil
}
