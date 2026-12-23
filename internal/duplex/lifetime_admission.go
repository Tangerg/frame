package duplex

import (
	"context"
	"errors"

	"github.com/Tangerg/frame/sdk/go"
	"github.com/Tangerg/frame/sdk/go/wire"
)

func AdmissionError(err error) error {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	switch {
	case errors.Is(err, frame.ErrCapacity):
		return errors.Join(&wire.Problem{Code: spec.Errors.Capacity, Message: "instance work capacity reached"}, err)
	case errors.Is(err, frame.ErrClosed):
		return errors.Join(&wire.Problem{Code: spec.Errors.Closed, Message: "instance is retiring"}, err)
	default:
		return err
	}
}
