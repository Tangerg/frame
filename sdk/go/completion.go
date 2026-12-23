package frame

import (
	"context"
	"sync"
)

// AwaitCompletion joins a result published by its owner. A value or close
// already observable when the wait ends takes precedence over cancellation.
func AwaitCompletion[T any](ctx context.Context, completed <-chan T) (T, error) {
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
		return empty, ContextError(ctx)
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
func (c *Completion[T]) Completed() bool { return isClosed(c.done) }

// Wait returns the published result, or why this wait ended without it.
func (c *Completion[T]) Wait(ctx context.Context) (T, error) {
	if _, err := AwaitCompletion(ctx, c.done); err != nil {
		var empty T
		return empty, err
	}
	return c.result, c.err
}

// Retryable is an operation that has to succeed once. Its callers share one
// attempt at a time, and each of them learns how the attempt it joined ended.
// A failure stands until a caller asks for another attempt.
type Retryable[T any] struct {
	run     func() (T, error)
	settled chan struct{}

	mu      sync.Mutex
	latest  *Completion[T]
	failure error
}

func NewRetryable[T any](run func() (T, error)) *Retryable[T] {
	return &Retryable[T]{run: run, settled: make(chan struct{})}
}

// Attempt returns the attempt in progress, or begins one unless an earlier one
// succeeded.
func (r *Retryable[T]) Attempt() *Completion[T] {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.latest == nil || r.failure != nil && r.latest.Completed() {
		r.beginLocked()
	}
	return r.latest
}

// Start returns the latest attempt and begins only the first one. A caller that
// was not asked to try again uses it to observe what already happened.
func (r *Retryable[T]) Start() *Completion[T] {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.latest == nil {
		r.beginLocked()
	}
	return r.latest
}

func (r *Retryable[T]) beginLocked() {
	attempt := NewCompletion[T]()
	r.latest = attempt
	go func() {
		var result T
		err := ErrCallbackExited
		defer func() {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.failure = err
			// Whoever learns of the success must already find it settled.
			if err == nil {
				close(r.settled)
			}
			attempt.Complete(result, err)
		}()
		result, err = r.run()
	}()
}

// Started reports whether any attempt has begun.
func (r *Retryable[T]) Started() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.latest != nil
}

// Failure returns the failure that no attempt has overcome yet. It stays visible
// while another attempt runs.
func (r *Retryable[T]) Failure() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.failure
}

// Settled is closed once an attempt succeeded, however many failed before it.
func (r *Retryable[T]) Settled() <-chan struct{} { return r.settled }
