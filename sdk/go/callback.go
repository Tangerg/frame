package frame

import (
	"context"
	"errors"
	"fmt"
)

// ErrCallbackPanic classifies an error converted from a callback panic. A
// panic is never a cancellation, even when it aborted a cancellable context.
var ErrCallbackPanic = errors.New("frame: callback panicked")

// ErrCallbackExited identifies an owned callback that ended its goroutine
// without returning a result.
var ErrCallbackExited = errors.New("frame: callback exited without returning")

func CallbackPanicError(callback string, value any) error {
	if cause, ok := value.(error); ok {
		return fmt.Errorf("%w: %s: %w", ErrCallbackPanic, callback, captureError(cause))
	}
	detail := diagnosticText(func() string { return fmt.Sprint(value) })
	return fmt.Errorf("%w: %s: %s", ErrCallbackPanic, callback, detail)
}

// InvokeCallback turns a plugin callback's panic into its error, so one failing
// plugin cannot abandon the caller's remaining cleanup or settlement.
func InvokeCallback(name string, callback func() error) (err error) {
	defer func() {
		if value := recover(); value != nil {
			err = CallbackPanicError(name, value)
		}
	}()
	return callback()
}

func invokeCancel(cancel func(error), cause error) error {
	return InvokeCallback("resource cancellation", func() error {
		cancel(cause)
		return nil
	})
}

// Only ResourceReleased proves release; a panic or any other state leaves the
// resource pending until its owner confirms it.
func invokeResourceClose(ctx context.Context, closeResource func(context.Context) (ReleaseState, error)) (state ReleaseState, err error) {
	defer func() {
		if value := recover(); value != nil {
			state, err = ResourceUnconfirmed, CallbackPanicError("resource close", value)
		}
	}()
	return closeResource(ctx)
}
