package wasm_test

import (
	"bytes"
	"context"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/runtime/distribution"
	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/runtime/wasm"
	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
	"github.com/tetratelabs/wazero/sys"
)

const (
	unitID          = "worker"
	exportName      = "transform"
	guestEntry      = "transform.wasm"
	guestInputLimit = 32
)

func TestArchiveTransformUsesExactContractAndFreshGuest(t *testing.T) {
	fixture := newApplication(t, "lowercase", 32, frame.Query)
	use, err := fixture.acquire()
	testcheck.NoError(t, err)
	got, err := fixture.query(use, "Hello FRAME")
	if err != nil || got != "hello frame" {
		t.Fatalf("transform = %q, %v", got, err)
	}
	_, err = fixture.query(use, strings.Repeat("a", guestInputLimit))
	testcheck.ErrorIs(t, err, frame.ErrCapacity, "oversize input reached the guest")
	input, err := framevalue.EncodeJSON([]string{strings.Repeat("a", guestInputLimit)})
	testcheck.NoError(t, err)
	invocation, err := frame.NewQueryInvocation(exportName, input)
	testcheck.NoError(t, err)
	err = framehost.BorrowExport(fixture.ctx, use, fixture.export, func(ctx context.Context, service frame.Service) error {
		_, err := service.Invoke(ctx, invocation)
		return err
	})
	testcheck.ErrorIs(t, err, frame.ErrCapacity, "oversize input entered schema validation")
	_, err = use.Close(fixture.ctx)
	testcheck.NoError(t, err)
	testcheck.NoError(t, fixture.host.Retire(fixture.ctx, fixture.export.InstallationID))
	testcheck.NoError(t, fixture.host.WaitRetired(fixture.ctx, fixture.export.InstallationID))
}

func TestGuestLimitsSettleOnlyTheirOriginalCall(t *testing.T) {
	fixture := newApplication(t, "budgets", 32, frame.Query)
	use, err := fixture.acquire()
	testcheck.NoError(t, err)
	_, err = fixture.query(use, "loop")
	testcheck.ErrorIs(t, err, context.DeadlineExceeded, "unbounded guest ran past the call budget")
	for range 2 {
		if got, err := fixture.query(use, "grow"); err != nil || got != "bounded" {
			t.Fatalf("growth exceeded the configured memory cap or changed guest state: %q, %v", got, err)
		}
	}
}

func TestGuestDeniesHostImportCommandAndOversizeOutput(t *testing.T) {
	t.Run("host imports", func(t *testing.T) {
		fixture := newApplication(t, "host-import", 32, frame.Query)
		_, err := fixture.acquire()
		testcheck.ErrorIs(t, err, frame.ErrContractMismatch, "guest with a host import was prepared")
	})
	t.Run("commands", func(t *testing.T) {
		fixture := newApplication(t, "lowercase", 32, frame.Command)
		_, err := fixture.acquire()
		testcheck.ErrorIs(t, err, frame.ErrContractMismatch, "pure guest admitted a command")
	})
	t.Run("output", func(t *testing.T) {
		fixture := newApplication(t, "budgets", 5, frame.Query)
		use, err := fixture.acquire()
		testcheck.NoError(t, err)
		_, err = fixture.query(use, "grow")
		testcheck.ErrorIs(t, err, frame.ErrCapacity, "oversize output left guest memory")
	})
}

func TestTransformRejectsDataOutsideInitialMemory(t *testing.T) {
	app := newApplication(t, "insufficient-initial-memory", 32, frame.Query)
	_, err := app.acquire()
	testcheck.ErrorIs(t, err, frame.ErrContractMismatch, "acquire transform with insufficient initial memory")
}

type application struct {
	ctx    context.Context
	host   framehost.Host
	scope  framehost.ScopeGrant
	owner  frame.Lifetime
	export frame.ExportRef
	method frame.TypedMethod[string, string]
}

func (a application) acquire() (framehost.Use, error) {
	plan, err := a.host.Plan(a.ctx, framehost.PlanRequest{Roots: []frame.ExportRef{a.export}})
	if err != nil {
		return framehost.Use{}, err
	}
	return a.host.Acquire(a.ctx, plan, framehost.UseConfig{Owner: a.owner, Scope: a.scope})
}

func (a application) query(use framehost.Use, input string) (output string, err error) {
	err = framehost.BorrowExport(a.ctx, use, a.export, func(ctx context.Context, service frame.Service) error {
		output, err = a.method.Query(ctx, service, input)
		return err
	})
	return output, err
}

func newApplication(t *testing.T, guest string, outputBytes uint32, kind frame.MethodKind) application {
	t.Helper()
	module := readGuest(t, filepath.Join("testdata", guest+".wasm"))
	return installGuest(t, module, kind, func(store distribution.Store) (*wasm.Driver, error) {
		return wasm.New(store, wasm.Limits{ModuleBytes: 4096, MemoryPages: 1, InputBytes: guestInputLimit, OutputBytes: outputBytes, CallTimeout: 150 * time.Millisecond})
	})
}

func readGuest(t *testing.T, path string) []byte {
	t.Helper()
	module, err := os.ReadFile(path)
	testcheck.NoError(t, err)
	return module
}

func installGuest(t *testing.T, module []byte, kind frame.MethodKind, driverFor func(distribution.Store) (*wasm.Driver, error)) application {
	t.Helper()
	ctx := t.Context()
	cleanup := context.WithoutCancel(ctx)
	method, err := frame.NewTypedMethod[string, string](frame.MethodConfig{Name: exportName, Kind: kind})
	testcheck.NoError(t, err)
	capability, err := frame.NewCapability("examples.wasm.transform", method.Method())
	testcheck.NoError(t, err)
	contract, err := frame.NewPortableContract[frame.Service]("1", capability)
	testcheck.NoError(t, err)
	gate := framehost.NewAdmission()
	store, err := distribution.Open(distribution.Config{
		Directory: t.TempDir(), Admission: gate,
		Trust:    func(context.Context, distribution.Source, distribution.Release) error { return nil },
		Retained: func(context.Context, framevalue.Digest) (bool, error) { return false, nil },
	})
	testcheck.NoError(t, err)
	var imported framevalue.Digest
	t.Cleanup(func() {
		if imported.Validate() == nil {
			testcheck.Check(t, store.Remove(cleanup, imported))
		}
		testcheck.Check(t, store.Close(cleanup))
	})
	driver, err := driverFor(store)
	testcheck.NoError(t, err)
	host, err := framehost.New(ctx, framehost.Config{Authority: gate, Drivers: []framehost.Driver{driver}})
	testcheck.NoError(t, err)
	t.Cleanup(func() {
		_, err := host.Close(cleanup)
		testcheck.Check(t, err)
	})
	testcheck.NoError(t, host.Register(contract))
	root := t.TempDir()
	testcheck.NoError(t, os.WriteFile(filepath.Join(root, guestEntry), module, 0o600))
	var archive bytes.Buffer
	_, err = distribution.Build(ctx, root, distribution.Manifest{
		Package: "examples.wasm", Version: "1",
		Artifacts: []distribution.Artifact{{Path: guestEntry, Digest: framevalue.Hash(module), Size: int64(len(module))}},
		Units: []distribution.Unit{{
			ID: unitID, Profile: driver.Profile(), Module: &distribution.Module{Entry: guestEntry},
			Exports: []distribution.Export{{ExportDeclaration: frame.ExportDeclaration{Name: exportName, Contract: contract.Ref()}}},
		}},
	}, &archive)
	testcheck.NoError(t, err)
	path := filepath.Join(t.TempDir(), "plugin.zip")
	testcheck.NoError(t, os.WriteFile(path, archive.Bytes(), 0o600))
	lease, err := store.ImportArchive(ctx, path, new(framevalue.Hash(archive.Bytes())), nil)
	testcheck.NoError(t, err)
	imported = lease.Snapshot().Digest
	defer lease.Close()
	record, err := lease.Install(ctx, host, distribution.Installation{ID: "transformer", Enabled: true})
	testcheck.NoError(t, err)
	scope, err := gate.OpenScope(ctx, "wasm-consumer")
	testcheck.NoError(t, err)
	owner := frame.NewLifetime(context.Background())
	t.Cleanup(func() {
		_, err := owner.Close(cleanup)
		testcheck.Check(t, err)
	})
	return application{ctx: ctx, host: host, scope: scope, owner: owner, export: record.Unit(unitID).Export(exportName, contract.Ref()), method: method}
}

func TestWASIArchiveRunsWithoutAmbientAuthority(t *testing.T) {
	module := compileWASI(t)
	limits := wasm.WASILimits{
		Limits:        wasm.Limits{ModuleBytes: 8 << 20, MemoryPages: 256, InputBytes: 512, OutputBytes: 128, CallTimeout: 15 * time.Second},
		TableElements: 16 << 10,
	}
	t.Run("incompatible import", func(t *testing.T) {
		app := installWASI(t, readGuest(t, "testdata/wrong-wasi-import.wasm"), limits, nil)
		_, err := app.acquire()
		testcheck.ErrorIs(t, err, frame.ErrContractMismatch, "prepare with an incompatible WASI import")
	})
	diagnostics, err := os.Create(filepath.Join(t.TempDir(), "stderr"))
	testcheck.NoError(t, err)
	t.Cleanup(func() { _ = diagnostics.Close() })
	const hostLine = "written by the host\n"
	_, err = diagnostics.WriteString(hostLine)
	testcheck.NoError(t, err)
	app := installWASI(t, module, limits, diagnostics)
	use, err := app.acquire()
	testcheck.NoError(t, err)
	file := filepath.Join(t.TempDir(), "host-document.txt")
	testcheck.NoError(t, os.WriteFile(file, []byte("private fixture"), 0o600))
	const env = "FRAME_WASI_HOST_FIXTURE"
	t.Setenv(env, "private fixture")
	var listen net.ListenConfig
	listener, err := listen.Listen(t.Context(), "tcp4", "127.0.0.1:0")
	testcheck.NoError(t, err)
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
	_, err = app.query(use, strings.Repeat("a", int(limits.InputBytes)))
	testcheck.ErrorIs(t, err, frame.ErrCapacity, "capacity admitted an oversize request")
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
	explained, err := os.ReadFile(diagnostics.Name())
	testcheck.NoError(t, err)
	if text := string(explained); !strings.HasPrefix(text, hostLine) || !strings.HasSuffix(text, "\nthe command fails on request\n") {
		t.Fatalf("standard error of the guests: %q", text)
	}
	if got, err := app.query(use, "Fresh"); err != nil || got != "fresh" {
		t.Fatalf("fresh guest after failures: %q, %v", got, err)
	}
	_, err = use.Close(app.ctx)
	testcheck.NoError(t, err)
	testcheck.NoError(t, app.host.Retire(app.ctx, app.export.InstallationID))
	testcheck.NoError(t, app.host.WaitRetired(app.ctx, app.export.InstallationID))
	t.Run("call deadline", func(t *testing.T) {
		timed := limits
		timed.CallTimeout = 200 * time.Millisecond
		app := installWASI(t, module, timed, nil)
		use, err := app.acquire()
		testcheck.NoError(t, err)
		_, err = app.query(use, "loop")
		testcheck.ErrorIs(t, err, context.DeadlineExceeded, "computation did not hit its deadline")
		_, err = use.Close(app.ctx)
		testcheck.NoError(t, err)
	})
	t.Run("growing table", func(t *testing.T) {
		app := installWASI(t, []byte(tableGrowingCommand), limits, nil)
		_, err := app.acquire()
		testcheck.Error(t, err, "guest could grow its function table")
	})
	t.Run("table budget", func(t *testing.T) {
		limited := limits
		limited.TableElements = 1
		app := installWASI(t, module, limited, nil)
		_, err := app.acquire()
		testcheck.ErrorIs(t, err, frame.ErrCapacity, "oversize function table reached the interpreter")
	})
}

const tableGrowingCommand = "\x00asm\x01\x00\x00\x00" +
	"\x01\x04\x01\x60\x00\x00" + // type: () -> ()
	"\x03\x02\x01\x00" + // function
	"\x04\x04\x01\x70\x00\x01" + // table: one funcref
	"\x07\x0a\x01\x06_start\x00\x00" + // export
	"\x0a\x0c\x01\x0a\x00\xd0\x70\x41\x01\xfc\x0f\x00\x1a\x0b" // code: table.grow by one null funcref

func installWASI(t *testing.T, module []byte, limits wasm.WASILimits, stderr *os.File) application {
	t.Helper()
	return installGuest(t, module, frame.Query, func(store distribution.Store) (*wasm.Driver, error) {
		return wasm.NewWASI(store, limits, stderr)
	})
}

func compileWASI(t *testing.T) []byte {
	t.Helper()
	path := filepath.Join(t.TempDir(), "command.wasm")
	command := exec.CommandContext(t.Context(), "go", "build", "-o", path, "./testdata/wasi-command.go")
	command.Env = append(command.Environ(), "GOOS=wasip1", "GOARCH=wasm", "GOWORK=off")
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("compile wasi command: %v\n%s", err, output)
	}
	return readGuest(t, path)
}
