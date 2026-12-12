package frame

import (
	"context"
	"errors"

	"github.com/Tangerg/frame/sdk/go/value"
)

// Cancellation and transport loss cannot settle an accepted business effect.
var ErrOutcomeUnknown = errors.New("frame: outcome unknown")

// Service is one already bound export. Only the member names in that export's
// published contract can be invoked; equal member names across exports are independent.
type Service interface {
	Invoke(context.Context, Invocation) (value.JSON, error)
}
type Handler func(context.Context, Invocation) (value.JSON, error)

func (f Handler) Invoke(ctx context.Context, invocation Invocation) (value.JSON, error) {
	return f(ctx, invocation)
}

// Send returns after the receiver has accepted the chunk. A sender belongs
// to one call, which joins its accepted deliveries before returning.
type Send[Chunk any] func(context.Context, Chunk) error

type StreamingService interface {
	Service
	Stream(context.Context, Invocation, Send[value.JSON]) (value.JSON, error)
}
