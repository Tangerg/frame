package wasm

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/imports/wasi_snapshot_preview1"
	"github.com/tetratelabs/wazero/sys"
)

const wasiEntry = "_start"

type wasiGuest struct{ stderr *os.File }

type wasiCommand struct {
	runtime     wazero.Runtime
	module      wazero.CompiledModule
	config      wazero.ModuleConfig
	outputBytes uint32
}

func (g wasiGuest) bind(ctx context.Context, runtime wazero.Runtime, compiled wazero.CompiledModule, outputBytes uint32) (guestExecution, error) {
	if !signatureMatches(compiled.ExportedFunctions()[wasiEntry], nil) {
		return nil, fmt.Errorf("%w: a WASI command must export %s without parameters and results", frame.ErrContractMismatch, wasiEntry)
	}
	if _, err := wasi_snapshot_preview1.Instantiate(ctx, runtime); err != nil {
		return nil, err
	}
	config := isolatedGuest()
	if g.stderr != nil {
		// With the file itself, the guest could also truncate it.
		config = config.WithStderr(struct{ io.Writer }{g.stderr})
	}
	return (wasiCommand{runtime, compiled, config, outputBytes}).execute, nil
}

func (w wasiCommand) execute(ctx context.Context, input []byte) (_ framevalue.JSON, err error) {
	output := limitedOutput{maximum: w.outputBytes}
	config := w.config.WithStdin(bytes.NewReader(input)).WithStdout(&output)
	instance, err := w.runtime.InstantiateModule(ctx, w.module, config)
	if err != nil {
		return framevalue.JSON{}, err
	}
	defer func() { err = errors.Join(err, instance.Close(context.Background())) }()
	_, err = instance.ExportedFunction(wasiEntry).Call(ctx)
	if exit, ok := errors.AsType[*sys.ExitError](err); ok && exit.ExitCode() == 0 {
		err = nil
	}
	if output.exceeded {
		return framevalue.JSON{}, errors.Join(errGuestOutputLimit, err)
	}
	if err != nil {
		return framevalue.JSON{}, err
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
