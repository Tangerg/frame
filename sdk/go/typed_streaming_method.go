package frame

import (
	"context"
	"errors"
	"reflect"

	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

// Send delivers one chunk and returns after the receiver accepted it.
type Send[Chunk any] func(context.Context, Chunk) error

// TypedStreamingMethod keeps the Go types of a streaming member with its
// descriptor, as TypedMethod does for a unary member.
type TypedStreamingMethod[Input, Chunk, Output any] struct{ method *Method }

func NewTypedStreamingMethod[Input, Chunk, Output any](config MethodConfig) (TypedStreamingMethod[Input, Chunk, Output], error) {
	method, err := NewStreamingMethod[Input, Chunk, Output](config)
	return TypedStreamingMethod[Input, Chunk, Output]{method}, err
}

// BindTypedStreamingMethod adopts a streaming method its contract owner
// already admitted.
func BindTypedStreamingMethod[Input, Chunk, Output any](method *Method) (TypedStreamingMethod[Input, Chunk, Output], error) {
	if method == nil || !method.Streaming() {
		return TypedStreamingMethod[Input, Chunk, Output]{}, ErrContractMismatch
	}
	if err := admitCodecs(method.Name(), reflect.TypeFor[Input](), reflect.TypeFor[Chunk](), reflect.TypeFor[Output]()); err != nil {
		return TypedStreamingMethod[Input, Chunk, Output]{}, err
	}
	return TypedStreamingMethod[Input, Chunk, Output]{new(*method)}, nil
}

func (m TypedStreamingMethod[Input, Chunk, Output]) Descriptor() MethodDescriptor {
	return m.method.Descriptor()
}
func (m TypedStreamingMethod[Input, Chunk, Output]) Method() *Method { return new(*m.method) }

func (m TypedStreamingMethod[Input, Chunk, Output]) ImplementQuery(handler func(context.Context, Input, Send[Chunk]) (Output, error)) (Implementation, error) {
	if handler == nil {
		return Implementation{}, ErrInvalid
	}
	return m.implement(Query, func(ctx context.Context, _ string, input Input, send Send[Chunk]) (Output, error) {
		return handler(ctx, input, send)
	})
}

func (m TypedStreamingMethod[Input, Chunk, Output]) ImplementCommand(handler func(context.Context, string, Input, Send[Chunk]) (Output, error)) (Implementation, error) {
	return m.implement(Command, handler)
}

func (m TypedStreamingMethod[Input, Chunk, Output]) implement(kind MethodKind, handler func(context.Context, string, Input, Send[Chunk]) (Output, error)) (Implementation, error) {
	if m.method == nil || handler == nil {
		return Implementation{}, ErrInvalid
	}
	if m.method.Kind() != kind {
		return Implementation{}, ErrContractMismatch
	}
	return m.ImplementInvocation(func(ctx context.Context, invocation Invocation, input Input, send Send[Chunk]) (Output, error) {
		return handler(ctx, invocation.CommandID(), input, send)
	})
}

// ImplementInvocation also hands the handler its admitted invocation, for an
// owner that retains outcomes against the exact admitted input bytes.
func (m TypedStreamingMethod[Input, Chunk, Output]) ImplementInvocation(handler func(context.Context, Invocation, Input, Send[Chunk]) (Output, error)) (Implementation, error) {
	if m.method == nil || handler == nil {
		return Implementation{}, ErrInvalid
	}
	return m.method.HandleStream(func(ctx context.Context, invocation Invocation, emit Emit) (framevalue.JSON, error) {
		input, err := decodeInput[Input](ctx, m.method, invocation)
		if err != nil {
			return framevalue.JSON{}, err
		}
		return settle(handler(ctx, invocation, input, func(ctx context.Context, chunk Chunk) error {
			encoded, err := framevalue.EncodeJSON(chunk)
			if err != nil {
				return err
			}
			return emit(ctx, encoded)
		}))
	}), nil
}

func (m TypedStreamingMethod[Input, Chunk, Output]) Query(ctx context.Context, service Service, input Input, receive Send[Chunk]) (Output, error) {
	return m.call(ctx, service, input, receive, NewQueryInvocation)
}

func (m TypedStreamingMethod[Input, Chunk, Output]) Command(ctx context.Context, service Service, commandID string, input Input, receive Send[Chunk]) (Output, error) {
	return m.call(ctx, service, input, receive, commandInvocationOf(commandID))
}

func (m TypedStreamingMethod[Input, Chunk, Output]) call(ctx context.Context, service Service, input Input, receive Send[Chunk], of invocationOf) (Output, error) {
	var output Output
	streaming, ok := service.(StreamingService)
	if !ok || receive == nil {
		return output, ErrContractMismatch
	}
	invocation, err := prepareInvocation(ctx, m.method, input, of)
	if err != nil {
		return output, err
	}
	reply, err := streaming.Stream(ctx, invocation, func(ctx context.Context, raw framevalue.JSON) error {
		if err := m.method.ValidateChunk(raw.Bytes()); err != nil {
			return errors.Join(ErrContractMismatch, err)
		}
		var chunk Chunk
		if err := framevalue.DecodeValue(raw.Bytes(), &chunk, m.method.Name()); err != nil {
			return err
		}
		return receive(ctx, chunk)
	})
	if err != nil {
		return output, err
	}
	return decodeOutput[Output](m.method, reply)
}
