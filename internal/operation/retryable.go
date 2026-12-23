package operation

import (
	"sync"

	"github.com/Tangerg/frame/sdk/go"
)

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

func (r *Retryable[T]) Attempt() *Completion[T] {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.latest == nil || r.failure != nil && r.latest.Completed() {
		r.beginLocked()
	}
	return r.latest
}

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
		err := frame.ErrCallbackExited
		defer func() {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.failure = err
			if err == nil {
				close(r.settled)
			}
			attempt.Complete(result, err)
		}()
		result, err = r.run()
	}()
}

func (r *Retryable[T]) Started() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.latest != nil
}

func (r *Retryable[T]) Failure() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.failure
}

func (r *Retryable[T]) Settled() <-chan struct{} { return r.settled }
