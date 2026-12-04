package host_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/Tangerg/frame/sdk/go"
	framehost "github.com/Tangerg/frame/sdk/go/host"
)

func TestSetupPublishesItsReturnedExports(t *testing.T) {
	ctx := testContext(t)
	host := testHost(t, framehost.Config{})
	contract, err := framehost.NewContract[string]("setup.result", "1")
	if err != nil {
		t.Fatal(err)
	}
	if err := host.Register(contract); err != nil {
		t.Fatal(err)
	}
	first := framehost.Export("first", contract)
	returned := framehost.Export("returned", contract)
	var original framehost.Setup
	var activations atomic.Int32
	plugin := installNative(t, host, "setup-result", framehost.Unit{
		Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo, Exports: framehost.Exports(first, returned)},
		Setup: func(_ context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
			original = setup
			if err := setup.OnActivate(func(context.Context) error { activations.Add(1); return nil }); err != nil {
				return nil, err
			}
			setup = framehost.Setup{}
			return []framehost.ExportValue{first.Value("first value"), returned.Value("returned value")}, nil
		},
	})
	firstSource := source("setup-result", plugin, "main", "first", contract.Ref())
	returnedSource := source("setup-result", plugin, "main", "returned", contract.Ref())
	binding, err := host.Activate(ctx, firstSource, returnedSource)
	if err != nil {
		t.Fatalf("one Setup could not collect its whole result: %v", err)
	}
	if activations.Load() != 1 {
		t.Fatalf("original activation ran %d times", activations.Load())
	}
	owner, grant := ownerAndScope(t, host)
	use, err := host.Acquire(ctx, binding, framehost.UseConfig{Owner: owner, Scope: grant})
	if err != nil {
		t.Fatal(err)
	}
	defer use.Close(context.Background())
	for _, expected := range []struct {
		source framehost.ExportRef
		value  string
	}{{firstSource, "first value"}, {returnedSource, "returned value"}} {
		if err := framehost.BorrowExport(ctx, use, expected.source, func(_ context.Context, value string) error {
			if value != expected.value {
				t.Errorf("original result changed: %q", value)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := original.OnActivate(func(context.Context) error { return nil }); !errors.Is(err, frame.ErrClosed) {
		t.Fatalf("activation registration outlived the original call: %v", err)
	}
}

func TestSetupRejectsDuplicatesAcrossItsWholeResult(t *testing.T) {
	ctx := testContext(t)
	host := testHost(t, framehost.Config{})
	contract, err := framehost.NewContract[string]("setup.duplicate", "1")
	if err != nil {
		t.Fatal(err)
	}
	if err := host.Register(contract); err != nil {
		t.Fatal(err)
	}
	output := framehost.Export("value", contract)
	var activated, cleaned atomic.Int32
	plugin := installNative(t, host, "duplicate-result", framehost.Unit{
		Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo, Exports: framehost.Exports(output)},
		Setup: func(_ context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
			if _, err := setup.Cleanup("original result", func() error { cleaned.Add(1); return nil }); err != nil {
				return nil, err
			}
			if err := setup.OnActivate(func(context.Context) error { activated.Add(1); return nil }); err != nil {
				return nil, err
			}
			return []framehost.ExportValue{output.Value("first"), output.Value("second")}, nil
		},
	})
	if _, err := host.Activate(ctx, source("duplicate-result", plugin, "main", "value", contract.Ref())); !errors.Is(err, frame.ErrInvalid) {
		t.Fatalf("duplicate was not refused at whole-result admission: %v", err)
	}
	if err := host.WaitRetired(ctx, "duplicate-result"); err != nil {
		t.Fatal(err)
	}
	snapshot, err := host.Snapshot(ctx, contract.Ref())
	if err != nil {
		t.Fatal(err)
	}
	candidates, err := snapshot.Candidates(contract.Ref())
	if err != nil || len(candidates) != 0 || activated.Load() != 0 || cleaned.Load() != 1 {
		t.Fatalf("refused result escaped its original preparation: candidates=%d activations=%d cleanups=%d error=%v", len(candidates), activated.Load(), cleaned.Load(), err)
	}
}

func TestInterruptedSetupSealsItsWholeResult(t *testing.T) {
	cause := errors.New("original setup result interrupted")
	for _, interruption := range []struct {
		name string
		run  func() error
	}{
		{name: "error", run: func() error { return cause }},
		{name: "panic", run: func() error { panic(cause) }},
	} {
		t.Run(interruption.name, func(t *testing.T) {
			ctx := testContext(t)
			host := testHost(t, framehost.Config{})
			contract, err := framehost.NewContract[string]("setup.interrupted", "1")
			if err != nil {
				t.Fatal(err)
			}
			if err := host.Register(contract); err != nil {
				t.Fatal(err)
			}
			output := framehost.Export("value", contract)
			var original framehost.Setup
			var activated, cleaned atomic.Int32
			unit := framehost.Unit{
				Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo, Exports: framehost.Exports(output)},
				Setup: func(_ context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
					original = setup
					if _, err := setup.Cleanup("original preparation", func() error { cleaned.Add(1); return nil }); err != nil {
						return nil, err
					}
					if err := setup.OnActivate(func(context.Context) error { activated.Add(1); return nil }); err != nil {
						return nil, err
					}
					return []framehost.ExportValue{output.Value("original value")}, interruption.run()
				},
			}
			plugin := installNative(t, host, "interrupted-result", unit)
			_, err = host.Activate(ctx, source("interrupted-result", plugin, "main", "value", contract.Ref()))
			if !errors.Is(err, cause) {
				t.Fatalf("original interruption did not conclude preparation: %v", err)
			}
			if err := host.WaitRetired(ctx, "interrupted-result"); err != nil {
				t.Fatal(err)
			}
			if activated.Load() != 0 || cleaned.Load() != 1 {
				t.Fatalf("interruption changed the original exit: activations=%d cleanups=%d", activated.Load(), cleaned.Load())
			}
			if err := original.OnActivate(func(context.Context) error { return nil }); !errors.Is(err, frame.ErrClosed) {
				t.Fatalf("ended result accepted another activation: %v", err)
			}
		})
	}
}
