package wasm

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
	"github.com/tetratelabs/wazero"
)

type guestExecution func(context.Context, []byte) (framevalue.JSON, error)

var errGuestOutputLimit = fmt.Errorf("%w: the output of the guest exceeds OutputBytes", frame.ErrCapacity)

func (execute guestExecution) transport(limit uint32, timeout time.Duration) frame.Transport {
	return frame.Transport{MaxInputBytes: limit, Call: func(ctx context.Context, invocation frame.Invocation, _ frame.Send[framevalue.JSON]) (framevalue.JSON, error) {
		call, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		result, err := execute(call, invocation.Input().Bytes())
		if err := errors.Join(err, frame.ContextError(call)); err != nil {
			return framevalue.JSON{}, err
		}
		return result, nil
	}}
}

func isolatedGuest() wazero.ModuleConfig {
	return wazero.NewModuleConfig().WithName("").WithStartFunctions()
}

func guestJSON(data []byte) (framevalue.JSON, error) {
	result, err := framevalue.ParseJSON(data)
	if err != nil {
		return framevalue.JSON{}, errors.Join(frame.ErrContractMismatch, err)
	}
	return result, nil
}
