package wasm

import (
	"context"
	"errors"
	"fmt"

	"github.com/Tangerg/frame/sdk/go"
	"github.com/Tangerg/frame/sdk/go/value"
	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
)

type transform struct {
	runtime     wazero.Runtime
	module      wazero.CompiledModule
	outputBytes uint32
}

func bindTransform(_ context.Context, runtime wazero.Runtime, compiled wazero.CompiledModule, outputBytes uint32) (guestExecution, error) {
	functions := compiled.ExportedFunctions()
	if compiled.ExportedMemories()[memoryExport] == nil ||
		!signatureMatches(functions[allocateExport], []api.ValueType{api.ValueTypeI32}, api.ValueTypeI32) ||
		!signatureMatches(functions[transformExport], []api.ValueType{api.ValueTypeI32, api.ValueTypeI32}, api.ValueTypeI64) {
		return nil, fmt.Errorf("%w: wasm module does not export the transform ABI", frame.ErrContractMismatch)
	}
	return (transform{runtime, compiled, outputBytes}).execute, nil
}

func (t transform) execute(ctx context.Context, input []byte) (_ value.JSON, err error) {
	instance, err := t.runtime.InstantiateModule(ctx, t.module, isolatedGuest())
	if err != nil {
		return value.JSON{}, err
	}
	defer func() { err = errors.Join(err, instance.Close(context.Background())) }()
	memory := instance.ExportedMemory(memoryExport)
	allocated, err := instance.ExportedFunction(allocateExport).Call(ctx, uint64(len(input)))
	if err != nil {
		return value.JSON{}, err
	}
	offset := uint32(allocated[0])
	if !memory.Write(offset, input) {
		return value.JSON{}, fmt.Errorf("%w: wasm input outside guest memory", frame.ErrContractMismatch)
	}
	returned, err := instance.ExportedFunction(transformExport).Call(ctx, uint64(offset), uint64(len(input)))
	if err != nil {
		return value.JSON{}, err
	}
	const bitsPerWord = 32
	resultOffset, resultBytes := uint32(returned[0]>>bitsPerWord), uint32(returned[0])
	if resultBytes > t.outputBytes {
		return value.JSON{}, errGuestOutputLimit
	}
	result, ok := memory.Read(resultOffset, resultBytes)
	if !ok {
		return value.JSON{}, fmt.Errorf("%w: wasm output outside guest memory", frame.ErrContractMismatch)
	}
	return guestJSON(result)
}
