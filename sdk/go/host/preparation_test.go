package host_test

import (
	"context"
	"errors"
	"runtime"
	"sync/atomic"
	"testing"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	"github.com/Tangerg/frame/sdk/go/value"
)

type preparationFailure string

func (e preparationFailure) Error() string { return string(e) }

const metadataFailure preparationFailure = "original metadata callback failure"

type panickingMetadataEncoder struct{ value.JSON }

func (panickingMetadataEncoder) MarshalJSON() ([]byte, error) { panic(metadataFailure) }

type panickingMetadataDecoder struct{ value.JSON }

func (*panickingMetadataDecoder) UnmarshalJSON([]byte) error { panic(metadataFailure) }

func TestMetadataCallbacksConcludeOriginalPreparation(t *testing.T) {
	encoded, err := value.ParseJSON([]byte(`"metadata"`))
	testcheck.NoError(t, err)
	t.Run("encoder panic", func(t *testing.T) {
		testMetadataPreparationFailure(t, panickingMetadataEncoder{encoded}, metadataFailure)
	})
	t.Run("decoder panic", func(t *testing.T) {
		testMetadataPreparationFailure(t, panickingMetadataDecoder{encoded}, metadataFailure)
	})
}

func metadataTestPoint[M any](t *testing.T, host framehost.Host) framehost.Point[M, string] {
	t.Helper()
	descriptor := []byte(`{"protocol":"metadata-boundary"}`)
	service, err := framehost.NewDescriptorContract[string]("metadata.value", "1", descriptor)
	testcheck.NoError(t, err)
	point, err := framehost.NewPortablePoint[M]("metadata.point", "1", []byte(`true`), service)
	testcheck.NoError(t, err)
	testcheck.NoError(t, host.Register(service, point))
	return point
}

func testMetadataPreparationFailure[M any](t *testing.T, metadata M, cause error) {
	t.Helper()
	host := testHost(t, framehost.Config{})
	point := metadataTestPoint[M](t, host)
	var cleanups atomic.Int64
	plugin := installNative(t, host, "provider", framehost.Unit{
		Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo, Exports: []framehost.ExportDeclaration{{Name: "member", Contract: point.Ref()}}},
		Setup: func(_ context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
			if _, err := setup.Cleanup("original provider", func() error { cleanups.Add(1); return nil }); err != nil {
				return nil, err
			}
			return []framehost.ExportValue{framehost.Offer("member", point).Value(metadata, "value")}, nil
		},
	})
	_, err := host.Activate(testContext(t), source("provider", plugin, "main", "member", point.Ref()))
	testcheck.ErrorIs(t, err, cause, "metadata callback lost original preparation result")
	testcheck.NoError(t, host.WaitRetired(testContext(t), "provider"))
	if cleanups.Load() != 1 {
		t.Fatalf("failed preparation did not release its original resource once: %d", cleanups.Load())
	}
	snapshot, err := host.Snapshot(testContext(t), point.Ref())
	testcheck.NoError(t, err)
	candidates, err := framehost.Candidates(snapshot, point)
	if err != nil || len(candidates) != 0 {
		t.Fatalf("failed preparation published a partial contribution: %d, %v", len(candidates), err)
	}
}

type exportBatchDriver struct {
	output   []framehost.ExportValue
	validate func(framehost.ExportValue) error
	cleanups atomic.Int64
}

func (*exportBatchDriver) Profile() framehost.Profile { return "test.export-validator" }
func (d *exportBatchDriver) Prepare(_ context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
	_, err := setup.Cleanup("original driver resource", func() error { d.cleanups.Add(1); return nil })
	return d.output, err
}
func (d *exportBatchDriver) ValidateExport(_ string, value framehost.ExportValue) error {
	return d.validate(value)
}

func TestExportValidationSeesTheCompleteSetupResult(t *testing.T) {
	contract, err := framehost.NewContract[string]("test.value", "1")
	testcheck.NoError(t, err)
	first := framehost.Export("first", contract)
	second := framehost.Export("second", contract)
	for _, tc := range []struct {
		name   string
		output []framehost.ExportValue
		want   error
	}{
		{"missing declaration", []framehost.ExportValue{first.Value("one")}, frame.ErrContractMismatch},
		{"duplicate name", []framehost.ExportValue{first.Value("one"), first.Value("two")}, frame.ErrInvalid},
		{"validator panic", []framehost.ExportValue{first.Value("one"), second.Value("two")}, metadataFailure},
		{"callback changes returned slice", []framehost.ExportValue{first.Value("one"), second.Value("two")}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			driver := &exportBatchDriver{output: tc.output}
			var calls int
			driver.validate = func(export framehost.ExportValue) error {
				calls++
				if tc.want != nil {
					panic(metadataFailure)
				}
				if calls == 1 {
					driver.output[1] = first.Value("replacement")
				} else if export.Name != "second" || export.Value != "two" {
					return errors.New("validator received a replacement export")
				}
				return nil
			}
			host := testHost(t, framehost.Config{Drivers: []framehost.Driver{driver}})
			testcheck.NoError(t, host.Register(contract))
			unit := framehost.UnitDeclaration{ID: "main", Profile: driver.Profile(), Exports: framehost.Exports(first, second)}
			plugin := installNative(t, host, "provider", framehost.Unit{Declaration: unit})
			_, err := host.Activate(t.Context(), source("provider", plugin, "main", "first", contract.Ref()))
			if !errors.Is(err, tc.want) {
				t.Fatalf("activation: got %v, want %v", err, tc.want)
			}
			if tc.want == nil {
				if calls != 2 {
					t.Fatalf("validator calls = %d, want 2", calls)
				}
				return
			}
			if tc.want != metadataFailure && calls != 0 {
				t.Fatalf("invalid batch invoked %d validators", calls)
			}
			testcheck.NoError(t, host.WaitRetired(testContext(t), "provider"))
			if driver.cleanups.Load() != 1 {
				t.Fatalf("failed preparation cleanup count = %d", driver.cleanups.Load())
			}
		})
	}
}

type observedMetadata struct {
	value.JSON
	encodes *atomic.Int64
}

func (m observedMetadata) MarshalJSON() ([]byte, error) {
	m.encodes.Add(1)
	return m.JSON.MarshalJSON()
}

func TestScopeFencedDuringSetupRefusesMetadataCallback(t *testing.T) {
	previous := runtime.GOMAXPROCS(1)
	defer runtime.GOMAXPROCS(previous)
	host := testHost(t, framehost.Config{})
	point := metadataTestPoint[observedMetadata](t, host)
	owner, grant := ownerAndScope(t, host)
	encoded, err := value.ParseJSON([]byte(`"metadata"`))
	testcheck.NoError(t, err)
	var encodes atomic.Int64
	plugin := installNative(t, host, "provider", framehost.Unit{
		Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo, Exports: []framehost.ExportDeclaration{{Name: "member", Contract: point.Ref()}}},
		Setup: func(context.Context, framehost.Setup) ([]framehost.ExportValue, error) {
			host.Admission().FenceScope(grant.ID())
			return []framehost.ExportValue{framehost.Offer("member", point).Value(observedMetadata{JSON: encoded, encodes: &encodes}, "value")}, nil
		},
	})
	use, err := host.AcquireUnit(testContext(t), "", framehost.UnitRef{InstallationID: "provider", Release: plugin.Revision(), UnitID: "main"}, framehost.UseConfig{Owner: owner, Scope: grant})
	if use.Valid() || err == nil || encodes.Load() != 0 {
		t.Fatalf("fenced preparation ran metadata code: use=%v, encodes=%d, error=%v", use, encodes.Load(), err)
	}
}

func TestSetupPublishesItsReturnedExports(t *testing.T) {
	ctx := testContext(t)
	host := testHost(t, framehost.Config{})
	contract, err := framehost.NewContract[string]("setup.result", "1")
	testcheck.NoError(t, err)
	testcheck.NoError(t, host.Register(contract))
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
	testcheck.NoError(t, err)
	defer use.Close(context.Background())
	for _, expected := range []struct {
		source framehost.ExportRef
		value  string
	}{{firstSource, "first value"}, {returnedSource, "returned value"}} {
		testcheck.NoError(t, framehost.BorrowExport(ctx, use, expected.source, func(_ context.Context, value string) error {
			if value != expected.value {
				t.Errorf("original result changed: %q", value)
			}
			return nil
		}))
	}
	testcheck.ErrorIs(t, original.OnActivate(func(context.Context) error { return nil }), frame.ErrClosed, "activation registration outlived the original call")
}

func TestSetupRejectsDuplicatesAcrossItsWholeResult(t *testing.T) {
	ctx := testContext(t)
	host := testHost(t, framehost.Config{})
	contract, err := framehost.NewContract[string]("setup.duplicate", "1")
	testcheck.NoError(t, err)
	testcheck.NoError(t, host.Register(contract))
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
	_, err = host.Activate(ctx, source("duplicate-result", plugin, "main", "value", contract.Ref()))
	testcheck.ErrorIs(t, err, frame.ErrInvalid, "duplicate was not refused at whole-result admission")
	testcheck.NoError(t, host.WaitRetired(ctx, "duplicate-result"))
	snapshot, err := host.Snapshot(ctx, contract.Ref())
	testcheck.NoError(t, err)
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
			testcheck.NoError(t, err)
			testcheck.NoError(t, host.Register(contract))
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
			testcheck.ErrorIs(t, err, cause, "original interruption did not conclude preparation")
			testcheck.NoError(t, host.WaitRetired(ctx, "interrupted-result"))
			if activated.Load() != 0 || cleaned.Load() != 1 {
				t.Fatalf("interruption changed the original exit: activations=%d cleanups=%d", activated.Load(), cleaned.Load())
			}
			testcheck.ErrorIs(t, original.OnActivate(func(context.Context) error { return nil }), frame.ErrClosed, "ended result accepted another activation")
		})
	}
}
