package operation

import (
	"sync"

	"github.com/Tangerg/frame/sdk/go"
)

// Retryable is an operation that has to succeed once. Its callers share one
// attempt at a time, and each of them learns how the attempt it joined ended.
// A failure stands until a caller asks for another attempt.
//
// An attempt runs in a goroutine of its own, so a panic in it is a defect that
// ends the process. Its owner calls foreign code through frame.InvokeCallback,
// which turns that code's panic into the failure of the attempt.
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
		err := frame.ErrCallbackExited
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
