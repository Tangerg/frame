package frame

import (
	"context"
	"errors"
	"reflect"

	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

type StreamHandler func(context.Context, Invocation, Send[framevalue.JSON]) (framevalue.JSON, error)

// HandleStream binds a wire-level handler to this exact streaming method.
func (m Method) HandleStream(handler StreamHandler) Implementation {
	if handler == nil {
		return Implementation{}
	}
	return Implementation{method: m, stream: func(ctx context.Context, invocation Invocation, emit Send[framevalue.JSON]) (framevalue.JSON, error) {
		return RunStream(ctx, func(ctx context.Context, send Send[framevalue.JSON]) (framevalue.JSON, error) {
			result, err := handler(ctx, invocation, send)
			return result, HandlerFailure(err)
		}, emit)
	}}
}

// TypedStreamingMethod keeps the Go types of a streaming member with its
// descriptor, as TypedMethod does for a unary member.
type TypedStreamingMethod[Input, Chunk, Output any] struct{ method Method }

func NewTypedStreamingMethod[Input, Chunk, Output any](config MethodConfig) (TypedStreamingMethod[Input, Chunk, Output], error) {
	method, err := NewStreamingMethod[Input, Chunk, Output](config)
	return TypedStreamingMethod[Input, Chunk, Output]{method}, err
}

// BindTypedStreamingMethod adopts a streaming method its contract owner
// already admitted.
func BindTypedStreamingMethod[Input, Chunk, Output any](method Method) (TypedStreamingMethod[Input, Chunk, Output], error) {
	if !method.Valid() || !method.Streaming() {
		return TypedStreamingMethod[Input, Chunk, Output]{}, ErrContractMismatch
	}
	if err := admitCodecs(method.Name(), reflect.TypeFor[Input](), reflect.TypeFor[Chunk](), reflect.TypeFor[Output]()); err != nil {
		return TypedStreamingMethod[Input, Chunk, Output]{}, err
	}
	return TypedStreamingMethod[Input, Chunk, Output]{method}, nil
}

func (m TypedStreamingMethod[Input, Chunk, Output]) Method() Method { return m.method }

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
	if !m.method.Valid() || handler == nil {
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
	if !m.method.Valid() || handler == nil {
		return Implementation{}, ErrInvalid
	}
	return Implementation{method: m.method, stream: func(ctx context.Context, invocation Invocation, emit Send[framevalue.JSON]) (framevalue.JSON, error) {
		input, err := decodeInput[Input](ctx, m.method, invocation)
		if err != nil {
			return framevalue.JSON{}, err
		}
		return settle(RunStream(ctx, func(ctx context.Context, send Send[Chunk]) (Output, error) {
			return handler(ctx, invocation, input, send)
		}, func(ctx context.Context, chunk Chunk) error {
			encoded, err := framevalue.EncodeJSON(chunk)
			if err != nil {
				return err
			}
			return emit(ctx, encoded)
		}))
	}}, nil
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
	invocation, err := prepareInvocation(ctx, m.method, service, input, of)
	if err != nil {
		return output, err
	}
	reply, err := RunStream(ctx, func(ctx context.Context, send Send[framevalue.JSON]) (framevalue.JSON, error) {
		return streaming.Stream(ctx, invocation, send)
	}, func(ctx context.Context, raw framevalue.JSON) error {
		document := raw.Bytes()
		if err := m.method.ValidateChunk(document); err != nil {
			return errors.Join(ErrContractMismatch, err)
		}
		var chunk Chunk
		if err := framevalue.DecodeValue(document, &chunk, m.method.Name()); err != nil {
			return err
		}
		return receive(ctx, chunk)
	})
	if err != nil {
		return output, err
	}
	return decodeOutput[Output](m.method, reply)
}

func (s implemented) Stream(ctx context.Context, invocation Invocation, emit Send[framevalue.JSON]) (framevalue.JSON, error) {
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
