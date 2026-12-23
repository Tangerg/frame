package operation

import (
	"context"

	"github.com/Tangerg/frame/sdk/go"
)

func Await[T any](ctx context.Context, completed <-chan T) (T, error) {
	select {
	case result := <-completed:
		return result, nil
	case <-ctx.Done():
	}
	select {
	case result := <-completed:
		return result, nil
	default:
		var empty T
		return empty, frame.ContextError(ctx)
	}
}

type Completion[T any] struct {
	done   chan struct{}
	result T
	err    error
}

func NewCompletion[T any]() *Completion[T] {
	return &Completion[T]{done: make(chan struct{})}
}

func (c *Completion[T]) Complete(result T, err error) {
	c.result, c.err = result, err
	close(c.done)
}

func (c *Completion[T]) Done() <-chan struct{} { return c.done }

func (c *Completion[T]) Completed() bool {
	select {
	case <-c.done:
		return true
	default:
		return false
	}
}

func (c *Completion[T]) Wait(ctx context.Context) (T, error) {
	if _, err := Await(ctx, c.done); err != nil {
		var empty T
		return empty, err
	}
	return c.result, c.err
}
