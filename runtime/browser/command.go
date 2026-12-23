package browser

import (
	"context"
	"fmt"
	"sync"

	"github.com/Tangerg/frame/internal/operation"
	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/sdk/go"
	"github.com/Tangerg/frame/sdk/go/value"
)

// commands lets a Runtime repeat a command whose reply it lost. A name answers
// with its first run for as long as what that run created exists. A failed run
// created nothing and is forgotten, so repeating it evaluates the command anew.
type commands[T any] struct {
	mu   sync.Mutex
	runs map[string]*commandRun[T]
}

type commandRun[T any] struct {
	*operation.Completion[T]
	request value.Digest
}

var errCommandInterrupted = fmt.Errorf("%w: command interrupted", framehost.ErrUnavailable)

func (c *commands[T]) once(ctx context.Context, name string, request any, run func() (T, error)) (result T, err error) {
	digest, err := requestDigest(request)
	if err != nil {
		return result, err
	}
	current, repeated := c.claim(name, digest)
	if repeated {
		if current.request != digest {
			return result, frame.ErrConflict
		}
		return current.Wait(ctx)
	}
	// A metadata decoder may panic or exit this goroutine, so only a run that
	// returns replaces the interruption it started with.
	err = errCommandInterrupted
	defer func() {
		if err != nil {
			c.release(name, current)
		}
		current.Complete(result, err)
	}()
	result, err = run()
	return result, err
}

func (c *commands[T]) claim(name string, request value.Digest) (run *commandRun[T], repeated bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if run := c.runs[name]; run != nil {
		return run, true
	}
	if c.runs == nil {
		c.runs = make(map[string]*commandRun[T])
	}
	run = &commandRun[T]{Completion: operation.NewCompletion[T](), request: request}
	c.runs[name] = run
	return run, false
}

func (c *commands[T]) release(name string, run *commandRun[T]) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.runs[name] == run {
		delete(c.runs, name)
	}
}

// created joins the run that owns name and reports what it created, if it did.
func (c *commands[T]) created(ctx context.Context, name string) (result T, found bool, err error) {
	c.mu.Lock()
	run := c.runs[name]
	c.mu.Unlock()
	if run == nil {
		return result, false, nil
	}
	if _, err := operation.Await(ctx, run.Done()); err != nil {
		return result, false, err
	}
	result, failure := run.Wait(ctx)
	return result, failure == nil, nil
}

// forget frees the name once what its run created is gone.
func (c *commands[T]) forget(name string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.runs, name)
}
