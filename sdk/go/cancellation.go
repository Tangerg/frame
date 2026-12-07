package frame

import (
	"context"
	"errors"
)

// ContextError keeps cancellation's standard category alongside the owner's
// cause without invoking plugin-controlled diagnostic methods.
func ContextError(ctx context.Context) error {
	err := ctx.Err()
	if err == nil {
		return nil
	}
	// Distinct dynamic types compare unequal without inspecting the cause.
	if cause := context.Cause(ctx); cause != err {
		return errors.Join(err, cause)
	}
	return err
}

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
