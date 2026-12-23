package frame

import (
	"context"
	"errors"
)

// ContextError returns nil until ctx ends. The error then matches both
// ctx.Err() and the cancellation cause.
func ContextError(ctx context.Context) error {
	err := ctx.Err()
	if err == nil {
		return nil
	}
	if cause := context.Cause(ctx); cause != err {
		return errors.Join(err, cause)
	}
	return err
}
