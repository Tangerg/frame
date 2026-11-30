package wasm

import (
	"context"
	"errors"
	"fmt"

	"github.com/Tangerg/frame"
	"github.com/Tangerg/frame/value"
	"github.com/tetratelabs/wazero"
)

type transform struct {
	runtime wazero.Runtime
	module  wazero.CompiledModule
	method  *frame.Method
	limits  Limits
}

func (t *transform) Invoke(ctx context.Context, invocation frame.Invocation) (_ value.JSON, err error) {
	if err := t.method.ValidateInvocation(invocation); err != nil {
		return value.JSON{}, err
	}
	if err := frame.ContextError(ctx); err != nil {
		return value.JSON{}, err
	}
	input := invocation.Input()
	if uint64(len(input.String())) > uint64(t.limits.InputBytes) {
		return value.JSON{}, fmt.Errorf("%w: wasm input bytes", frame.ErrCapacity)
	}
	call, cancel := context.WithTimeout(ctx, t.limits.CallTimeout)
	defer cancel()
	// Each original query owns fresh guest memory and globals. Its synchronous
	// engine calls have to return before the Host can release the borrow.
	instance, err := t.runtime.InstantiateModule(call, t.module, wazero.NewModuleConfig().WithName("").WithStartFunctions())
	if err != nil {
		return value.JSON{}, errors.Join(err, frame.ContextError(call))
	}
	defer func() { err = errors.Join(err, instance.Close(context.Background())) }()
	memory := instance.ExportedMemory(memoryExport)
	raw := input.Bytes()
	allocated, err := instance.ExportedFunction(allocateExport).Call(call, uint64(len(raw)))
	if err != nil {
		return value.JSON{}, errors.Join(err, frame.ContextError(call))
	}
	offset := uint32(allocated[0])
	if !memory.Write(offset, raw) {
		return value.JSON{}, fmt.Errorf("%w: wasm input outside guest memory", frame.ErrContractMismatch)
	}
	returned, err := instance.ExportedFunction(transformExport).Call(call, uint64(offset), uint64(len(raw)))
	if err != nil {
		return value.JSON{}, errors.Join(err, frame.ContextError(call))
	}
	const bitsPerWord = 32
	resultOffset, resultBytes := uint32(returned[0]>>bitsPerWord), uint32(returned[0])
	if resultBytes > t.limits.OutputBytes {
		return value.JSON{}, fmt.Errorf("%w: wasm output bytes", frame.ErrCapacity)
	}
	result, ok := memory.Read(resultOffset, resultBytes)
	if !ok {
		return value.JSON{}, fmt.Errorf("%w: wasm output outside guest memory", frame.ErrContractMismatch)
	}
	admitted, err := value.ParseJSON(result)
	if err != nil {
		return value.JSON{}, errors.Join(frame.ErrContractMismatch, err)
	}
	if err := t.method.ValidateOutput(admitted.Bytes()); err != nil {
		return value.JSON{}, errors.Join(frame.ErrContractMismatch, err)
	}
	if err := frame.ContextError(call); err != nil {
		return value.JSON{}, err
	}
	return admitted, nil
}
