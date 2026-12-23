package host_test

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/Tangerg/frame/internal/testcheck"
	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

func benchmarkGraph(b *testing.B, count int) (framehost.Host, framehost.BindingPlan, framehost.ScopeGrant) {
	b.Helper()
	ctx := b.Context()
	host, err := framehost.New(ctx, framehost.Config{})
	testcheck.NoError(b, err)
	b.Cleanup(func() {
		if outcome, err := host.Close(context.Background()); err != nil || !outcome.Released {
			b.Errorf("close benchmark host: %+v, %v", outcome, err)
		}
	})
	contract, err := frame.NewContract[int]("benchmark.value", "1")
	testcheck.NoError(b, err)
	testcheck.NoError(b, host.Register(contract))
	release := framevalue.Hash([]byte(fmt.Sprintf("benchmark-chain-%d", count)))
	ref := func(index int) frame.ExportRef {
		return frame.ExportRef{InstallationID: "benchmark", Release: release, UnitID: frame.UnitID(fmt.Sprintf("unit%d", index)), Export: "value", Contract: contract.Ref()}
	}
	units := make([]frame.Unit, count)
	for index := range count {
		declaration := frame.UnitDeclaration{ID: ref(index).UnitID, Profile: frame.NativeGo, Exports: []frame.ExportDeclaration{{Name: "value", Contract: contract.Ref()}}}
		if index > 0 {
			declaration.Imports = []frame.ImportDeclaration{{Slot: "previous", Contract: contract.Ref(), Fixed: []frame.ExportRef{ref(index - 1)}}}
		}
		units[index] = frame.Unit{Declaration: declaration, Setup: func(_ context.Context, setup frame.Setup) ([]frame.ExportValue, error) {
			value := 0
			if index > 0 {
				var err error
				value, err = frame.Required("previous", contract).Get(setup)
				if err != nil {
					return nil, err
				}
			}
			return []frame.ExportValue{frame.Export("value", contract).Value(value + 1)}, nil
		}}
	}
	plugin, err := frame.Define(frame.Definition{Revision: release, Units: units})
	testcheck.NoError(b, err)
	if _, err := host.Install(ctx, framehost.InstallationConfig{ID: "benchmark", Plugin: plugin, Enabled: true}); err != nil {
		b.Fatal(err)
	}
	binding, err := activate(ctx, host, exportRoots(ref(count-1)))
	testcheck.NoError(b, err)
	scope, err := host.Admission().OpenScope(ctx, "benchmark")
	testcheck.NoError(b, err)
	return host, binding, scope
}

func BenchmarkPlanDependencyChain(b *testing.B) {
	for _, count := range []int{1, 32, 256} {
		b.Run(fmt.Sprintf("units-%d", count), func(b *testing.B) {
			host, binding, _ := benchmarkGraph(b, count)
			snapshot, err := binding.Snapshot()
			testcheck.NoError(b, err)
			b.ReportAllocs()
			for b.Loop() {
				_, err := host.Plan(b.Context(), exportRoots(snapshot.Roots...))
				testcheck.NoError(b, err)
			}
		})
	}
}

func BenchmarkNativeValueBorrow(b *testing.B) {
	for _, mode := range []string{"direct", "original-use"} {
		b.Run(mode, func(b *testing.B) {
			host, binding, scope := benchmarkGraph(b, 1)
			owner := frame.NewLifetime(b.Context())
			defer owner.Close(context.Background())
			use, err := host.Acquire(b.Context(), binding, framehost.UseConfig{Owner: owner, Scope: scope})
			testcheck.NoError(b, err)
			defer use.Close(context.Background())
			consume := func(_ context.Context, value int) error {
				if value != 1 {
					return fmt.Errorf("unexpected value: %d", value)
				}
				return nil
			}
			root := use.Sources()[0]
			b.ReportAllocs()
			for b.Loop() {
				if mode == "direct" {
					err = consume(b.Context(), 1)
				} else {
					err = framehost.BorrowExport(b.Context(), use, root, consume)
				}
				testcheck.NoError(b, err)
			}
		})
	}
}

// Admission inside a Use follows the instances it can reach, not how many of
// its roots share them.
func BenchmarkBorrowBesideSharedRoots(b *testing.B) {
	for _, count := range []int{1, 32} {
		b.Run(fmt.Sprintf("roots-%d", count), func(b *testing.B) {
			host, chain, scope := benchmarkGraph(b, 32)
			snapshot, err := chain.Snapshot()
			testcheck.NoError(b, err)
			var roots []frame.ExportRef
			for _, unit := range snapshot.Units[len(snapshot.Units)-count:] {
				roots = append(roots, unit.Source.Export("value", snapshot.Roots[0].Contract))
			}
			binding, err := activate(b.Context(), host, exportRoots(roots...))
			testcheck.NoError(b, err)
			owner := frame.NewLifetime(b.Context())
			defer owner.Close(context.Background())
			use, err := host.Acquire(b.Context(), binding, framehost.UseConfig{Owner: owner, Scope: scope})
			testcheck.NoError(b, err)
			b.ReportAllocs()
			for b.Loop() {
				testcheck.NoError(b, framehost.BorrowExport(b.Context(), use, snapshot.Roots[0], func(context.Context, int) error { return nil }))
			}
		})
	}
}

func BenchmarkBindingAcquireAndClose(b *testing.B) {
	for _, count := range []int{1, 8, 32} {
		b.Run(fmt.Sprintf("units-%d", count), func(b *testing.B) {
			host, binding, scope := benchmarkGraph(b, count)
			owner := frame.NewLifetime(b.Context())
			defer owner.Close(context.Background())
			b.ReportAllocs()
			for b.Loop() {
				use, err := host.Acquire(b.Context(), binding, framehost.UseConfig{Owner: owner, Scope: scope})
				testcheck.NoError(b, err)
				if outcome, err := use.Close(b.Context()); err != nil || !outcome.Released {
					b.Fatalf("close acquired binding: %+v, %v", outcome, err)
				}
			}
		})
	}
}

// Admission cost follows the acquired graph, not the Host's other Uses.
func BenchmarkAcquireBesideHeldUses(b *testing.B) {
	for _, held := range []int{0, 1024, 4000} {
		b.Run(fmt.Sprintf("held-%d", held), func(b *testing.B) {
			host, binding, scope := benchmarkGraph(b, 1)
			owner := frame.NewLifetime(b.Context())
			defer owner.Close(context.Background())
			for range held {
				_, err := host.Acquire(b.Context(), binding, framehost.UseConfig{Owner: owner, Scope: scope})
				testcheck.NoError(b, err)
			}
			b.ReportAllocs()
			for b.Loop() {
				use, err := host.Acquire(b.Context(), binding, framehost.UseConfig{Owner: owner, Scope: scope})
				testcheck.NoError(b, err)
				if outcome, err := use.Close(b.Context()); err != nil || !outcome.Released {
					b.Fatalf("close acquired binding: %+v, %v", outcome, err)
				}
			}
		})
	}
}

func BenchmarkUseCancelAndJoin(b *testing.B) {
	host, binding, scope := benchmarkGraph(b, 1)
	owner := frame.NewLifetime(b.Context())
	defer owner.Close(context.Background())
	b.ReportAllocs()
	for b.Loop() {
		use, err := host.Acquire(b.Context(), binding, framehost.UseConfig{Owner: owner, Scope: scope})
		testcheck.NoError(b, err)
		work, err := use.Enter(b.Context())
		testcheck.NoError(b, err)
		go func() {
			<-work.Context().Done()
			work.Finish()
		}()
		if outcome, err := use.Close(b.Context()); err != nil || !outcome.Released {
			b.Fatalf("cancel and join original work: %+v, %v", outcome, err)
		}
	}
}

func BenchmarkTwoPointSelectionAndAcquire(b *testing.B) {
	for _, count := range []int{4, 32} {
		b.Run(fmt.Sprintf("candidates-%d-per-point", count), func(b *testing.B) {
			ctx := b.Context()
			host, err := framehost.New(ctx, framehost.Config{})
			testcheck.NoError(b, err)
			defer host.Close(context.Background())
			scope, err := host.Admission().OpenScope(ctx, "benchmark")
			testcheck.NoError(b, err)
			var points []frame.Point[int, int]
			var refs []frame.ContractRef
			var exports []frame.ExportDeclaration
			for _, name := range []string{"benchmark.first", "benchmark.second"} {
				point, err := frame.NewPoint[int, int](name, "1")
				testcheck.NoError(b, err)
				testcheck.NoError(b, host.Register(point))
				points = append(points, point)
				refs = append(refs, point.Ref())
				exports = append(exports, frame.ExportDeclaration{Name: name, Contract: point.Ref()})
			}
			units := make([]frame.Unit, count)
			for index := range units {
				id := frame.UnitID(fmt.Sprintf("provider-%d", index))
				units[index] = frame.Unit{
					Declaration: frame.UnitDeclaration{ID: id, Profile: frame.NativeGo, Exports: exports},
					Setup: func(context.Context, frame.Setup) ([]frame.ExportValue, error) {
						var values []frame.ExportValue
						for _, point := range points {
							values = append(values, frame.Offer(point.Ref().Name, point).Value(index, index))
						}
						return values, nil
					},
				}
			}
			plugin, err := frame.Define(frame.Definition{Revision: framevalue.Hash([]byte(b.Name())), Units: units})
			testcheck.NoError(b, err)
			installed, err := host.Install(ctx, framehost.InstallationConfig{ID: "providers", Plugin: plugin, Enabled: true})
			testcheck.NoError(b, err)
			for _, unit := range units {
				if _, err := start(ctx, host, scope, installed.Unit(unit.Declaration.ID)); err != nil {
					b.Fatal(err)
				}
			}
			owner := frame.NewLifetime(ctx)
			defer owner.Close(context.Background())
			lowest := func(candidates []framehost.Candidate[int, int]) (framehost.Candidate[int, int], error) {
				return slices.MinFunc(candidates, func(a, b framehost.Candidate[int, int]) int { return cmp.Compare(a.Metadata, b.Metadata) }), nil
			}
			b.ReportAllocs()
			for b.Loop() {
				snapshot, err := host.Snapshot(ctx, "", refs...)
				testcheck.NoError(b, err)
				selected := make([]framehost.SelectionRef, 0, len(points))
				for _, point := range points {
					selection, err := framehost.SelectOne(snapshot, point, "lowest-score", lowest)
					testcheck.NoError(b, err)
					selected = append(selected, selection.Ref())
				}
				plan, err := framehost.Capture(snapshot, selected...)
				testcheck.NoError(b, err)
				use, err := host.Acquire(ctx, plan, framehost.UseConfig{Owner: owner, Scope: scope})
				testcheck.NoError(b, err)
				if outcome, err := use.Close(ctx); err != nil || !outcome.Released {
					b.Fatalf("selected Use did not close: %+v, %v", outcome, err)
				}
			}
		})
	}
}
