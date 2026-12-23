// Package operation shares how work ended with everyone who waits for it.
package operation

import (
	"context"

	"github.com/Tangerg/frame/sdk/go"
)

// Await joins a result published by its owner. A value or close already
// observable when the wait ends takes precedence over cancellation.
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

// Completion is the one result of an operation. Its owner publishes it, and any
// number of callers may wait for it or read it later. A cancelled wait abandons
// only itself.
type Completion[T any] struct {
	done   chan struct{}
	result T
	err    error
}

func NewCompletion[T any]() *Completion[T] {
	return &Completion[T]{done: make(chan struct{})}
}

// Complete publishes the result. Only the operation's owner calls it, once.
func (c *Completion[T]) Complete(result T, err error) {
	c.result, c.err = result, err
	close(c.done)
}

// Done is closed once the result is published.
func (c *Completion[T]) Done() <-chan struct{} { return c.done }

// Completed reports whether the result is published, so that Wait would not block.
func (c *Completion[T]) Completed() bool {
	select {
	case <-c.done:
		return true
	default:
		return false
	}
}

// Wait returns the published result, or why this wait ended without it.
func (c *Completion[T]) Wait(ctx context.Context) (T, error) {
	if _, err := Await(ctx, c.done); err != nil {
		var empty T
		return empty, err
	}
	return c.result, c.err
}
