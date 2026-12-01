package wasm

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/Tangerg/frame"
	"github.com/Tangerg/frame/value"
	"github.com/tetratelabs/wazero"
)

type guestExecution func(context.Context, []byte) (value.JSON, error)

type guestQuery struct {
	method     *frame.Method
	inputBytes uint32
	timeout    time.Duration
	execute    guestExecution
}

var errGuestOutputLimit = fmt.Errorf("%w: wasm output bytes", frame.ErrCapacity)

func (q *guestQuery) Invoke(ctx context.Context, invocation frame.Invocation) (value.JSON, error) {
	if value.IsNil(ctx) {
		return value.JSON{}, frame.ErrInvalid
	}
	if err := frame.ContextError(ctx); err != nil {
		return value.JSON{}, err
	}
	if uint64(len(invocation.Input().String())) > uint64(q.inputBytes) {
		return value.JSON{}, fmt.Errorf("%w: wasm input bytes", frame.ErrCapacity)
	}
	if err := q.method.ValidateInvocation(invocation); err != nil {
		return value.JSON{}, err
	}
	call, cancel := context.WithTimeout(ctx, q.timeout)
	defer cancel()
	result, err := q.execute(call, invocation.Input().Bytes())
	if err != nil {
		return value.JSON{}, errors.Join(err, frame.ContextError(call))
	}
	if err := q.method.ValidateOutput(result.Bytes()); err != nil {
		return value.JSON{}, errors.Join(frame.ErrContractMismatch, err)
	}
	if err := frame.ContextError(call); err != nil {
		return value.JSON{}, err
	}
	return result, nil
}

func isolatedGuest() wazero.ModuleConfig {
	return wazero.NewModuleConfig().WithName("").WithStartFunctions()
}

func guestJSON(data []byte) (value.JSON, error) {
	result, err := value.ParseJSON(data)
	if err != nil {
		return value.JSON{}, errors.Join(frame.ErrContractMismatch, err)
	}
	return result, nil
}
