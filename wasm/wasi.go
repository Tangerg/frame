package wasm

import (
	"bytes"
	"context"
	"errors"
	"fmt"

	"github.com/Tangerg/frame"
	"github.com/Tangerg/frame/value"
	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/imports/wasi_snapshot_preview1"
	"github.com/tetratelabs/wazero/sys"
)

const wasiEntry = "_start"

type wasiCommand struct {
	runtime     wazero.Runtime
	module      wazero.CompiledModule
	outputBytes uint32
}

func bindWASI(ctx context.Context, runtime wazero.Runtime, compiled wazero.CompiledModule, outputBytes uint32) (guestExecution, error) {
	if !signatureMatches(compiled.ExportedFunctions()[wasiEntry], nil) {
		return nil, fmt.Errorf("%w: wasi command requires a nullary _start export with no results", frame.ErrContractMismatch)
	}
	if _, err := wasi_snapshot_preview1.Instantiate(ctx, runtime); err != nil {
		return nil, err
	}
	// Only Preview 1 is installed. Linking in this runtime checks the actual ABI
	// before publication, with both the core start section and _start disabled.
	guest, err := runtime.InstantiateModule(ctx, compiled, isolatedGuest())
	if err != nil {
		return nil, fmt.Errorf("%w: link wasi command: %w", frame.ErrContractMismatch, err)
	}
	if err := guest.Close(ctx); err != nil {
		return nil, err
	}
	return (wasiCommand{runtime, compiled, outputBytes}).execute, nil
}

func (w wasiCommand) execute(ctx context.Context, input []byte) (_ value.JSON, err error) {
	output := limitedOutput{maximum: w.outputBytes}
	// No preopen, listener, process arguments or environment crosses into WASI.
	// The only per-call inputs come through this guest's isolated stdin.
	config := isolatedGuest().WithStdin(bytes.NewReader(input)).WithStdout(&output)
	instance, err := w.runtime.InstantiateModule(ctx, w.module, config)
	if err != nil {
		return value.JSON{}, err
	}
	defer func() { err = errors.Join(err, instance.Close(context.Background())) }()
	_, err = instance.ExportedFunction(wasiEntry).Call(ctx)
	if exit, ok := errors.AsType[*sys.ExitError](err); ok && exit.ExitCode() == 0 {
		err = nil
	}
	if output.exceeded {
		return value.JSON{}, errors.Join(errGuestOutputLimit, err)
	}
	if err != nil {
		return value.JSON{}, err
	}
	return guestJSON(output.data.Bytes())
}

type limitedOutput struct {
	data     bytes.Buffer
	maximum  uint32
	exceeded bool
}

func (w *limitedOutput) Write(data []byte) (int, error) {
	if w.exceeded || uint64(w.data.Len())+uint64(len(data)) > uint64(w.maximum) {
		w.exceeded = true
		return 0, errGuestOutputLimit
	}
	return w.data.Write(data)
}
