package frame

import (
	"context"
	"errors"
	"sync"
)

var (
	errConcurrentDelivery = errors.New("frame: concurrent chunk delivery")
	errPendingDelivery    = errors.New("frame: stream ended with pending delivery")
)

type streamState uint8

const (
	streamIdle streamState = iota
	streamDelivering
	streamClosed
)

// Each endpoint owns its accepted deliveries. A producer's final result cannot
// erase the consumer's rejection or overtake an acknowledgement still in flight.
type streamCall[Chunk any] struct {
	receive Send[Chunk]
	ctx     context.Context
	abort   context.CancelCauseFunc
	mu      sync.Mutex
	state   streamState
	joined  chan struct{}
	failure error
}

// RunStream gives a producer a sender valid only for this call. Even when the
// producer ignores a rejected delivery or returns while one is pending, the
// caller waits for the receiver and gets an unknown outcome, never a result.
func RunStream[Chunk, Result any](ctx context.Context, produce func(context.Context, Send[Chunk]) (Result, error), receive Send[Chunk]) (result Result, err error) {
	if produce == nil || receive == nil {
		return result, ErrInvalid
	}
	ctx, abort := context.WithCancelCause(ctx)
	call := &streamCall[Chunk]{ctx: ctx, abort: abort, receive: receive}
	defer func() {
		err = call.finish(err)
		if err != nil {
			var zero Result
			result = zero
		}
	}()
	return produce(ctx, call.deliver)
}

func (s *streamCall[Chunk]) failLocked(cause error) error {
	if s.failure == nil {
		s.failure = errors.Join(ErrOutcomeUnknown, cause)
		s.abort(s.failure)
	}
	return s.failure
}

func (s *streamCall[Chunk]) deliver(wait context.Context, chunk Chunk) (err error) {
	s.mu.Lock()
	switch s.state {
	case streamClosed:
		s.mu.Unlock()
		return ErrClosed
	case streamDelivering:
		_ = s.failLocked(errConcurrentDelivery)
	}
	if s.failure != nil {
		defer s.mu.Unlock()
		return s.failure
	}
	s.state = streamDelivering
	s.mu.Unlock()
	err = ErrCallbackExited
	defer func() {
		if recovered := recover(); recovered != nil {
			err = CallbackPanicError("stream consumer", recovered)
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		if err != nil {
			err = s.failLocked(err)
		}
		if s.joined != nil {
			close(s.joined)
			s.joined = nil
		} else {
			s.state = streamIdle
		}
	}()
	if err := ContextError(s.ctx); err != nil {
		return err
	}
	if err := ContextError(wait); err != nil {
		return err
	}
	ctx, cancel := context.WithCancelCause(s.ctx)
	defer cancel(nil)
	// The producer normally sends with the stream context, already our parent.
	if wait != s.ctx && wait.Done() != nil {
		stop := context.AfterFunc(wait, func() { cancel(ContextError(wait)) })
		defer stop()
	}
	err = s.receive(ctx, chunk)
	if cause := ContextError(ctx); cause != nil {
		return errors.Join(err, cause)
	}
	// The wait can end before its cancellation callback runs.
	return errors.Join(err, ContextError(wait))
}

func (s *streamCall[Chunk]) finish(err error) error {
	s.mu.Lock()
	if s.state == streamDelivering {
		s.joined = make(chan struct{})
		_ = s.failLocked(errPendingDelivery)
	}
	s.state = streamClosed
	joined := s.joined
	s.mu.Unlock()
	if joined != nil {
		<-joined
	}
	if s.failure != nil && err != s.failure {
		err = errors.Join(err, s.failure)
	}
	s.abort(ErrClosed)
	// An escaped sender retains no receiver or request after the last delivery.
	s.receive, s.ctx, s.abort, s.failure = nil, nil, nil, nil
	return err
}
