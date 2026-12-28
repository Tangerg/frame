package wasm

import (
	"context"
	"errors"
	"fmt"

	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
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
		return nil, fmt.Errorf("%w: the module must export %s, %s and %s with the types that the profile %s requires", frame.ErrContractMismatch, memoryExport, allocateExport, transformExport, Profile)
	}
	return (transform{runtime, compiled, outputBytes}).execute, nil
}

func (t transform) execute(ctx context.Context, input []byte) (_ framevalue.JSON, err error) {
	instance, err := t.runtime.InstantiateModule(ctx, t.module, isolatedGuest())
	if err != nil {
		return framevalue.JSON{}, err
	}
	defer func() { err = errors.Join(err, instance.Close(context.Background())) }()
	memory := instance.ExportedMemory(memoryExport)
	allocated, err := instance.ExportedFunction(allocateExport).Call(ctx, uint64(len(input)))
	if err != nil {
		return framevalue.JSON{}, err
	}
	offset := uint32(allocated[0])
	if !memory.Write(offset, input) {
		return framevalue.JSON{}, fmt.Errorf("%w: %s returned an address outside the memory of the guest", frame.ErrContractMismatch, allocateExport)
	}
	returned, err := instance.ExportedFunction(transformExport).Call(ctx, uint64(offset), uint64(len(input)))
	if err != nil {
		return framevalue.JSON{}, err
	}
	const bitsPerWord = 32
	resultOffset, resultBytes := uint32(returned[0]>>bitsPerWord), uint32(returned[0])
	if resultBytes > t.outputBytes {
		return framevalue.JSON{}, errGuestOutputLimit
	}
	result, ok := memory.Read(resultOffset, resultBytes)
	if !ok {
		return framevalue.JSON{}, fmt.Errorf("%w: %s returned a result outside the memory of the guest", frame.ErrContractMismatch, transformExport)
	}
	return guestJSON(result)
}
