package frame

import (
	"context"
	"fmt"
)

func CallbackPanicError(callback string, value any) error {
	if cause, ok := value.(error); ok {
		return fmt.Errorf("frame: %s panicked: %w", callback, cause)
	}
	return fmt.Errorf("frame: %s panicked: %v", callback, value)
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
