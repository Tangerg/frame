package wasm_test

import (
	"context"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Tangerg/frame"
	"github.com/Tangerg/frame/distribution"
	"github.com/Tangerg/frame/wasm"
	"github.com/tetratelabs/wazero/sys"
)

func TestWASIArchiveRunsWithoutAmbientAuthority(t *testing.T) {
	module := compileWASI(t, "command")
	limits := wasm.WASILimits{
		Limits:        wasm.Limits{ModuleBytes: 8 << 20, MemoryPages: 256, InputBytes: 512, OutputBytes: 128, CallTimeout: 15 * time.Second},
		TableElements: 16 << 10,
	}
	t.Run("incompatible import", func(t *testing.T) {
		app := installWASI(t, compileWASI(t, "wrong-abi"), limits)
		if _, err := app.acquire(); !errors.Is(err, frame.ErrContractMismatch) {
			t.Fatalf("prepare with an incompatible WASI import: %v", err)
		}
	})
	app := installWASI(t, module, limits)
	use, err := app.acquire()
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "host-document.txt")
	if err := os.WriteFile(file, []byte("private fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	const env = "FRAME_WASI_HOST_FIXTURE"
	t.Setenv(env, "private fixture")
	var listen net.ListenConfig
	listener, err := listen.Listen(t.Context(), "tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	for _, probe := range []struct{ input, want string }{
		{"Hello FRAME", "hello frame"},
		{"file:" + file, "file denied"},
		{"environment:" + env, "environment empty"},
		{"network:" + listener.Addr().String(), "network denied"},
	} {
		if got, err := app.query(use, probe.input); err != nil || got != probe.want {
			t.Fatalf("query %q returned %q, want %q: %v", probe.input, got, probe.want, err)
		}
	}
	if _, err := app.query(use, strings.Repeat("a", int(limits.InputBytes))); !errors.Is(err, frame.ErrCapacity) {
		t.Fatalf("capacity admitted an oversize request: %v", err)
	}
	if _, err := app.query(use, "output"); !errors.Is(err, frame.ErrCapacity) {
		t.Fatalf("capacity admitted oversize stdout: %v", err)
	} else if exit, ok := errors.AsType[*sys.ExitError](err); !ok || exit.ExitCode() != 4 {
		t.Fatalf("stdout failure lost the command's exit status: %v", err)
	}
	if _, err := app.query(use, "memory"); err == nil {
		t.Fatal("allocation exceeded the guest's memory budget")
	} else if exit, ok := errors.AsType[*sys.ExitError](err); !ok || exit.ExitCode() == 0 || errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("memory limit did not terminate the guest before its deadline: %v", err)
	}
	if _, err := app.query(use, "failure"); err == nil {
		t.Fatal("nonzero exit succeeded")
	} else if exit, ok := errors.AsType[*sys.ExitError](err); !ok || exit.ExitCode() != 3 {
		t.Fatalf("guest exit evidence: %v", err)
	}
	if got, err := app.query(use, "Fresh"); err != nil || got != "fresh" {
		t.Fatalf("fresh guest after failures: %q, %v", got, err)
	}
	if _, err := use.Close(app.ctx); err != nil {
		t.Fatal(err)
	}
	if err := app.host.Retire(app.ctx, app.export.InstallationID); err != nil {
		t.Fatal(err)
	}
	if err := app.host.WaitRetired(app.ctx, app.export.InstallationID); err != nil {
		t.Fatal(err)
	}
	t.Run("call deadline", func(t *testing.T) {
		timed := limits
		timed.CallTimeout = time.Second
		app := installWASI(t, module, timed)
		use, err := app.acquire()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := app.query(use, "loop"); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("computation did not hit its deadline: %v", err)
		}
		if _, err := use.Close(app.ctx); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("table budget", func(t *testing.T) {
		limited := limits
		limited.TableElements = 1
		app := installWASI(t, module, limited)
		if _, err := app.acquire(); !errors.Is(err, frame.ErrCapacity) {
			t.Fatalf("oversize function table reached the interpreter: %v", err)
		}
	})
}

func installWASI(t *testing.T, module []byte, limits wasm.WASILimits) application {
	t.Helper()
	return installGuest(t, module, frame.Query, func(store distribution.Store) (*wasm.Driver, error) {
		return wasm.NewWASI(store, limits)
	})
}

func compileWASI(t *testing.T, guest string) []byte {
	t.Helper()
	path := filepath.Join(t.TempDir(), "command.wasm")
	command := exec.CommandContext(t.Context(), "go", "build", "-o", path, "./testdata/"+guest)
	command.Env = append(command.Environ(), "GOOS=wasip1", "GOARCH=wasm", "GOWORK=off")
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("compile wasi command: %v\n%s", err, output)
	}
	module, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return module
}
