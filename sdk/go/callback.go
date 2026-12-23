package frame

import (
	"context"
	"errors"
	"fmt"
)

// ErrCallbackPanic marks an error converted from a callback panic. A panic is
// never a cancellation, even when it aborted a cancellable context.
var ErrCallbackPanic = errors.New("frame: callback panicked")

var ErrCallbackExited = errors.New("frame: callback exited without returning")

func CallbackPanicError(callback string, value any) error {
	if cause, ok := value.(error); ok {
		return fmt.Errorf("%w: %s: %w", ErrCallbackPanic, callback, CaptureError(cause))
	}
	detail := diagnosticText(func() string { return fmt.Sprint(value) })
	return fmt.Errorf("%w: %s: %s", ErrCallbackPanic, callback, detail)
}

// InvokeCallback returns the callback's panic as its error.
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

func invokeResourceClose(ctx context.Context, closeResource func(context.Context) (ReleaseState, error)) (state ReleaseState, err error) {
	defer func() {
		if value := recover(); value != nil {
			state, err = ResourceUnconfirmed, CallbackPanicError("resource close", value)
		}
	}()
	return closeResource(ctx)
}
