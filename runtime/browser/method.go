package browser

import (
	"context"
	"reflect"

	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

type methodEffect uint8

const (
	observes methodEffect = iota
	mutates
)

type controlPayload struct {
	goType reflect.Type
	schema controlSchema
}

func payload[T any]() controlPayload {
	return controlPayload{reflect.TypeFor[T](), framevalue.SchemaFor[T]}
}

type controlMethod struct {
	name          string
	effect        methodEffect
	input, output controlPayload
	handle        func(*Bridge, context.Context, string, HTTPEnvelope) (any, error)
}

func requestMethod[I, O any](name string, effect methodEffect, call func(*Bridge, context.Context, string, I) (O, error)) controlMethod {
	return controlMethod{name: name, effect: effect, input: payload[I](), output: payload[O](), handle: func(b *Bridge, ctx context.Context, token string, envelope HTTPEnvelope) (any, error) {
		input, err := decodeInput[I](envelope.Input)
		if err != nil {
			return nil, err
		}
		return call(b, ctx, token, input)
	}}
}

func acknowledgement[I any](name string, effect methodEffect, call func(*Bridge, context.Context, string, I) error) controlMethod {
	method := requestMethod(name, effect, func(b *Bridge, ctx context.Context, token string, input I) (any, error) {
		return nil, call(b, ctx, token, input)
	})
	method.output = controlPayload{}
	return method
}

var controlMethods = []controlMethod{
	requestMethod("poll", observes, (*Bridge).Poll),
	acknowledgement("admit", mutates, (*Bridge).Admit),
	acknowledgement("ready", mutates, (*Bridge).Ready),
	requestMethod("snapshot", observes, (*Bridge).Snapshot),
	requestMethod("acquire", mutates, (*Bridge).Acquire),
	acknowledgement("publish", mutates, (*Bridge).Publish),
	acknowledgement("withdraw", mutates, (*Bridge).Withdraw),
	acknowledgement("prove", mutates, (*Bridge).Prove),
}

func (b *Bridge) dispatch(ctx context.Context, token string, request HTTPEnvelope) (any, error) {
	if request.Protocol != Protocol {
		return nil, tell(frame.ErrContractMismatch, "the Host speaks another control protocol; the page needs the Runtime of the same release")
	}
	for _, method := range controlMethods {
		if method.name == request.Method {
			return method.handle(b, ctx, token, request)
		}
	}
	return nil, tell(frame.ErrInvalid, "there is no control method %.64q", request.Method)
}
