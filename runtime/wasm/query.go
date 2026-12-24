package wasm

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/Tangerg/frame/sdk/go"
	"github.com/Tangerg/frame/sdk/go/value"
	"github.com/tetratelabs/wazero"
)

type guestExecution func(context.Context, []byte) (value.JSON, error)

var errGuestOutputLimit = fmt.Errorf("%w: the output of the guest exceeds OutputBytes", frame.ErrCapacity)

func (execute guestExecution) transport(limit uint32, timeout time.Duration) frame.Transport {
	return frame.Transport{MaxInputBytes: limit, Call: func(ctx context.Context, invocation frame.Invocation, _ frame.Send[value.JSON]) (value.JSON, error) {
		call, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		result, err := execute(call, invocation.Input().Bytes())
		if err := errors.Join(err, frame.ContextError(call)); err != nil {
			return value.JSON{}, err
		}
		return result, nil
	}}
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
