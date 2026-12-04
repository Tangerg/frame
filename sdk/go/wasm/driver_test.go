package wasm_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Tangerg/frame/sdk/go"
	"github.com/Tangerg/frame/sdk/go/distribution"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	"github.com/Tangerg/frame/sdk/go/value"
	"github.com/Tangerg/frame/sdk/go/wasm"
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
	if err != nil {
		t.Fatal(err)
	}
	got, err := fixture.query(use, "Hello FRAME")
	if err != nil || got != "hello frame" {
		t.Fatalf("transform = %q, %v", got, err)
	}
	if _, err := fixture.query(use, strings.Repeat("a", guestInputLimit)); !errors.Is(err, frame.ErrCapacity) {
		t.Fatalf("oversize input reached the guest: %v", err)
	}
	input, err := value.EncodeJSON([]string{strings.Repeat("a", guestInputLimit)})
	if err != nil {
		t.Fatal(err)
	}
	invocation, err := frame.NewQueryInvocation(exportName, input)
	if err != nil {
		t.Fatal(err)
	}
	err = framehost.BorrowExport(fixture.ctx, use, fixture.export, func(ctx context.Context, service frame.Service) error {
		_, err := service.Invoke(ctx, invocation)
		return err
	})
	if !errors.Is(err, frame.ErrCapacity) {
		t.Fatalf("oversize input entered schema validation: %v", err)
	}
	if _, err := use.Close(fixture.ctx); err != nil {
		t.Fatal(err)
	}
	if err := fixture.host.Retire(fixture.ctx, fixture.export.InstallationID); err != nil {
		t.Fatal(err)
	}
	if err := fixture.host.WaitRetired(fixture.ctx, fixture.export.InstallationID); err != nil {
		t.Fatal(err)
	}
}

func TestGuestLimitsSettleOnlyTheirOriginalCall(t *testing.T) {
	fixture := newApplication(t, "budgets", 32, frame.Query)
	use, err := fixture.acquire()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.query(use, "loop"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("unbounded guest ran past the call budget: %v", err)
	}
	for range 2 {
		if got, err := fixture.query(use, "grow"); err != nil || got != "bounded" {
			t.Fatalf("growth exceeded the configured memory cap or changed guest state: %q, %v", got, err)
		}
	}
}

func TestGuestDeniesHostImportCommandAndOversizeOutput(t *testing.T) {
	t.Run("host imports", func(t *testing.T) {
		fixture := newApplication(t, "host-import", 32, frame.Query)
		if _, err := fixture.acquire(); !errors.Is(err, frame.ErrContractMismatch) {
			t.Fatalf("guest with a host import was prepared: %v", err)
		}
	})
	t.Run("commands", func(t *testing.T) {
		fixture := newApplication(t, "lowercase", 32, frame.Command)
		if _, err := fixture.acquire(); !errors.Is(err, frame.ErrContractMismatch) {
			t.Fatalf("pure guest admitted a command: %v", err)
		}
	})
	t.Run("output", func(t *testing.T) {
		fixture := newApplication(t, "budgets", 5, frame.Query)
		use, err := fixture.acquire()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fixture.query(use, "grow"); !errors.Is(err, frame.ErrCapacity) {
			t.Fatalf("oversize output left guest memory: %v", err)
		}
	})
}

func TestTransformRejectsDataOutsideInitialMemory(t *testing.T) {
	app := newApplication(t, "insufficient-initial-memory", 32, frame.Query)
	if _, err := app.acquire(); !errors.Is(err, frame.ErrContractMismatch) {
		t.Fatalf("acquire transform with insufficient initial memory: %v", err)
	}
}

type application struct {
	ctx    context.Context
	host   framehost.Host
	scope  framehost.ScopeGrant
	owner  frame.Lifetime
	export framehost.ExportRef
	method frame.TypedMethod[string, string]
}

func (a application) acquire() (framehost.Use, error) {
	plan, err := a.host.Plan(a.ctx, a.export)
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
	if err != nil {
		t.Fatal(err)
	}
	return module
}

func installGuest(t *testing.T, module []byte, kind frame.MethodKind, driverFor func(distribution.Store) (*wasm.Driver, error)) application {
	t.Helper()
	ctx := t.Context()
	cleanup := context.WithoutCancel(ctx)
	method, err := frame.NewTypedMethod[string, string](frame.MethodConfig{Name: exportName, Kind: kind})
	if err != nil {
		t.Fatal(err)
	}
	capability, err := frame.NewCapability("examples.wasm.transform", method.Descriptor())
	if err != nil {
		t.Fatal(err)
	}
	contract, err := framehost.NewPortableContract[frame.Service]("1", capability)
	if err != nil {
		t.Fatal(err)
	}
	gate := framehost.NewAdmission()
	store, err := distribution.Open(distribution.Config{
		Directory: t.TempDir(), Admission: gate,
		Trust:    func(context.Context, distribution.Source, distribution.Release) error { return nil },
		Retained: func(context.Context, value.Digest) (bool, error) { return false, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	var imported value.Digest
	t.Cleanup(func() {
		if imported.Validate() == nil {
			if err := store.Remove(cleanup, imported); err != nil {
				t.Error(err)
			}
		}
		if err := store.Close(cleanup); err != nil {
			t.Error(err)
		}
	})
	driver, err := driverFor(store)
	if err != nil {
		t.Fatal(err)
	}
	host, err := framehost.New(ctx, framehost.Config{Authority: gate, Drivers: []framehost.Driver{driver}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := host.Close(cleanup); err != nil {
			t.Error(err)
		}
	})
	if err := host.Register(contract); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, guestEntry), module, 0600); err != nil {
		t.Fatal(err)
	}
	var archive bytes.Buffer
	_, err = distribution.Build(ctx, root, distribution.Manifest{
		Package: "examples.wasm", Version: "1",
		Artifacts: []distribution.Artifact{{Path: guestEntry, Digest: value.Hash(module), Size: int64(len(module))}},
		Units: []distribution.Unit{{
			ID: unitID, Profile: driver.Profile(), Module: &distribution.Module{Entry: guestEntry},
			Exports: []distribution.Export{{ExportDeclaration: framehost.ExportDeclaration{Name: exportName, Contract: contract.Ref()}}},
		}},
	}, &archive)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "plugin.zip")
	if err := os.WriteFile(path, archive.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	lease, err := store.ImportArchive(ctx, path, new(value.Hash(archive.Bytes())), nil)
	if err != nil {
		t.Fatal(err)
	}
	imported = lease.Snapshot().Digest
	defer lease.Close()
	record, err := lease.Install(ctx, host, distribution.Installation{ID: "transformer", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	scope, err := gate.OpenScope(ctx, "wasm-consumer")
	if err != nil {
		t.Fatal(err)
	}
	owner := frame.NewLifetime(context.Background())
	t.Cleanup(func() {
		if _, err := owner.Close(cleanup); err != nil {
			t.Error(err)
		}
	})
	return application{ctx: ctx, host: host, scope: scope, owner: owner, export: record.Unit(unitID).Export(exportName, contract.Ref()), method: method}
}
