package frame

import (
	"context"
	"fmt"
	"reflect"

	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

// TypedMethod binds a unary Method to its Go input and output types.
type TypedMethod[Input, Output any] struct{ method Method }

func NewTypedMethod[Input, Output any](config MethodConfig) (TypedMethod[Input, Output], error) {
	method, err := deriveMethod[Input, Output](config, nil)
	return TypedMethod[Input, Output]{method}, err
}

// BindTypedMethod adopts a unary method that is already admitted. The method
// keeps its schemas; the Go types only have to be portable.
func BindTypedMethod[Input, Output any](method Method) (TypedMethod[Input, Output], error) {
	if !method.Valid() || method.Streaming() {
		return TypedMethod[Input, Output]{}, fmt.Errorf("%w: the method is a zero value, or it streams", ErrContractMismatch)
	}
	if err := admitCodecs(method.Name(), reflect.TypeFor[Input](), reflect.TypeFor[Output]()); err != nil {
		return TypedMethod[Input, Output]{}, err
	}
	return TypedMethod[Input, Output]{method}, nil
}

func admitCodecs(name string, types ...reflect.Type) error {
	for _, codec := range types {
		if err := framevalue.ValidateType(codec); err != nil {
			return fmt.Errorf("frame: type %s of method %s: %w", codec, name, err)
		}
	}
	return nil
}

func (m TypedMethod[Input, Output]) Method() Method { return m.method }

var errNoHandler = fmt.Errorf("%w: an implementation needs a method and a handler", ErrInvalid)

func wrongKind(method Method, wanted MethodKind) error {
	return fmt.Errorf("%w: method %s is a %s, not a %s", ErrContractMismatch, method.Name(), method.Kind(), wanted)
}

func (m TypedMethod[Input, Output]) ImplementQuery(handler func(context.Context, Input) (Output, error)) (Implementation, error) {
	if handler == nil {
		return Implementation{}, errNoHandler
	}
	return m.implement(Query, func(ctx context.Context, _ string, input Input) (Output, error) {
		return handler(ctx, input)
	})
}

func (m TypedMethod[Input, Output]) ImplementCommand(handler func(context.Context, string, Input) (Output, error)) (Implementation, error) {
	return m.implement(Command, handler)
}

func (m TypedMethod[Input, Output]) implement(kind MethodKind, handler func(context.Context, string, Input) (Output, error)) (Implementation, error) {
	if !m.method.Valid() || handler == nil {
		return Implementation{}, errNoHandler
	}
	if m.method.Kind() != kind {
		return Implementation{}, wrongKind(m.method, kind)
	}
	return m.ImplementInvocation(func(ctx context.Context, invocation Invocation, input Input) (Output, error) {
		return handler(ctx, invocation.CommandID(), input)
	})
}

// ImplementInvocation gives the handler the admitted invocation with its
// exact input bytes.
func (m TypedMethod[Input, Output]) ImplementInvocation(handler func(context.Context, Invocation, Input) (Output, error)) (Implementation, error) {
	if !m.method.Valid() || handler == nil {
		return Implementation{}, errNoHandler
	}
	return Implementation{method: m.method, call: func(ctx context.Context, invocation Invocation, _ Send[framevalue.JSON]) (framevalue.JSON, error) {
		input, err := decodeInput[Input](ctx, m.method, invocation)
		if err != nil {
			return framevalue.JSON{}, err
		}
		return settle(handler(ctx, invocation, input))
	}}, nil
}

func decodeInput[Input any](ctx context.Context, method Method, invocation Invocation) (Input, error) {
	var input Input
	if err := framevalue.DecodeValue(invocation.Input().Bytes(), &input, method.Name()); err != nil {
		return input, fmt.Errorf("%w: input of method %s: %w", ErrContractMismatch, method.Name(), err)
	}
	return input, ContextError(ctx)
}

func settle[Output any](output Output, err error) (framevalue.JSON, error) {
	if err != nil {
		return framevalue.JSON{}, handlerFailure(err)
	}
	encoded, err := framevalue.EncodeJSON(output)
	if err != nil {
		return framevalue.JSON{}, fmt.Errorf("%w: encode the result: %w", ErrOutcomeUnknown, err)
	}
	return encoded, nil
}

func (m TypedMethod[Input, Output]) Query(ctx context.Context, service Service, input Input) (Output, error) {
	return callTyped[Output](ctx, service, m.method, input, NewQueryInvocation, nil)
}

func (m TypedMethod[Input, Output]) Command(ctx context.Context, service Service, commandID string, input Input) (Output, error) {
	return callTyped[Output](ctx, service, m.method, input, commandInvocationOf(commandID), nil)
}

type invocationOf func(string, framevalue.JSON) (Invocation, error)

func commandInvocationOf(commandID string) invocationOf {
	return func(member string, raw framevalue.JSON) (Invocation, error) {
		return NewCommandInvocation(commandID, member, raw)
	}
}

func callTyped[Output, Input any](ctx context.Context, service Service, method Method, input Input, of invocationOf, receive Send[framevalue.JSON]) (Output, error) {
	var output Output
	if !method.Valid() {
		return output, fmt.Errorf("%w: the method is a zero value", ErrInvalid)
	}
	if err := ContextError(ctx); err != nil {
		return output, err
	}
	member := service.member(method.Name())
	if !member.method.Valid() || member.method.Identity() != method.Identity() {
		return output, fmt.Errorf("%w: the service does not have this definition of method %s", ErrContractMismatch, method.Name())
	}
	raw, err := framevalue.EncodeJSON(input)
	if err != nil {
		return output, err
	}
	invocation, err := of(method.Name(), raw)
	if err != nil {
		return output, err
	}
	reply, err := member.dispatch(ctx, invocation, receive)
	if err != nil {
		return output, err
	}
	if err := framevalue.DecodeValue(reply.Bytes(), &output, method.Name()); err != nil {
		return output, fmt.Errorf("%w: result of method %s: %w", ErrOutcomeUnknown, method.Name(), err)
	}
	return output, nil
}
