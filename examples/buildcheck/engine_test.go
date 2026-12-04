package buildcheck_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Tangerg/frame/examples/buildcheck"
	"github.com/Tangerg/frame/internal/testcheck"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	"github.com/Tangerg/frame/sdk/go/value"
)

func engine(t *testing.T, text string) (buildcheck.Engine, context.Context) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	e, err := buildcheck.New(ctx, buildcheck.NewSource(text))
	testcheck.NoError(t, err)
	t.Cleanup(func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if err := e.Close(closeCtx); err != nil {
			t.Error(err)
		}
	})
	return e, ctx
}

func install(t *testing.T, ctx context.Context, e buildcheck.Engine, id string, exports ...framehost.ExportValue) {
	t.Helper()
	declarations := make([]framehost.ExportDeclaration, 0, len(exports))
	for _, export := range exports {
		declarations = append(declarations, framehost.ExportDeclaration{Name: export.Name, Contract: export.Contract})
	}
	plugin, err := framehost.Define(framehost.Definition{Revision: value.Hash([]byte(id)), Units: []framehost.Unit{{Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo, Exports: declarations}, Setup: func(context.Context, framehost.Setup) ([]framehost.ExportValue, error) { return exports, nil }}}})
	testcheck.NoError(t, err)
	if _, err := e.Host().Install(ctx, framehost.InstallationConfig{ID: framehost.InstallationID(id), Plugin: plugin, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	roots := make([]framehost.ExportRef, 0, len(exports))
	for _, export := range exports {
		roots = append(roots, framehost.ExportRef{InstallationID: framehost.InstallationID(id), Release: plugin.Revision(), UnitID: "main", Export: export.Name, Contract: export.Contract})
	}
	if _, err := e.Host().Activate(ctx, roots...); err != nil {
		t.Fatal(err)
	}
}

func TestConsumerComposesPassesDiagnosticsFormatterAndAround(t *testing.T) {
	e, ctx := engine(t, "  TODO hello  ")
	result, err := e.Run(ctx)
	testcheck.NoError(t, err)
	if result.Output != "compiled(TODO hello)" {
		t.Fatalf("sequential passes: %q", result.Output)
	}
	if !slices.Equal(result.Trace, []string{"trace:enter", "pass:normalize", "pass:emit", "trace:leave"}) {
		t.Fatalf("frozen around/pass order: %v", result.Trace)
	}
	if len(result.Diagnostics) != 1 || result.Diagnostics[0].Analyzer != "todo" {
		t.Fatalf("parallel diagnostics: %+v", result.Diagnostics)
	}
	if result.Patch.Text() != "TODO hello\n" || result.Patch.ExpectedRevision() != 1 {
		t.Fatalf("exclusive formatter: %+v", result.Patch)
	}
	if _, err := e.Source().Apply(result.Patch); err != nil {
		t.Fatal(err)
	}
}

func TestParallelAnalysisAndRevisionSafeWriteback(t *testing.T) {
	e, ctx := engine(t, "R1")
	started := make(chan string, 2)
	release := make(chan struct{})
	var exports []framehost.ExportValue
	for _, name := range []string{"left", "right"} {
		exports = append(exports, framehost.Offer(name, e.Contracts().Analyzers).Value(buildcheck.AnalyzerMetadata{Name: name, Required: true}, buildcheck.Analyzer(func(ctx context.Context, source buildcheck.SourceRevision) ([]buildcheck.Diagnostic, error) {
			started <- name
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-release:
				return []buildcheck.Diagnostic{{Analyzer: name, Message: source.Text, Line: 1}}, nil
			}
		})))
	}
	install(t, ctx, e, "parallel", exports...)
	type outcome struct {
		result buildcheck.Result
		err    error
	}
	done := make(chan outcome, 1)
	go func() { result, err := e.Run(ctx); done <- outcome{result, err} }()
	for range 2 {
		select {
		case <-started:
		case <-ctx.Done():
			t.Fatal("analyzers did not run concurrently")
		}
	}
	e.Source().Replace("R2")
	close(release)
	result := <-done
	if result.err != nil {
		t.Fatal(result.err)
	}
	if _, err := e.Source().Apply(result.result.Patch); !errors.Is(err, buildcheck.ErrStaleRevision) {
		t.Fatalf("R1 overwrote R2: %v", err)
	}
	if e.Source().Read().Text != "R2" {
		t.Fatal("source owner lost the newer revision")
	}
}

func TestEngineKeepsItsOriginalSource(t *testing.T) {
	source := buildcheck.NewSource("original")
	engine, err := buildcheck.New(t.Context(), source)
	testcheck.NoError(t, err)
	defer engine.Close(t.Context())
	source = buildcheck.NewSource("replacement")
	result, err := engine.Run(t.Context())
	if err != nil || result.Source.Text != "original" || source.Read().Text != "replacement" {
		t.Fatalf("source after rebinding: captured=%q, caller=%q, err=%v", result.Source.Text, source.Read().Text, err)
	}
}

func TestFormatterPatchCannotWriteAnotherSourceAtTheSameRevision(t *testing.T) {
	e, ctx := engine(t, "  original source  ")
	other := buildcheck.NewSource("another source")
	original := other.Read()
	result, err := e.Run(ctx)
	testcheck.NoError(t, err)
	if _, err := other.Apply(result.Patch); !errors.Is(err, buildcheck.ErrStaleRevision) {
		t.Fatalf("another source accepted the patch at the same revision: %v", err)
	}
	if other.Read() != original {
		t.Fatal("a foreign patch changed the other source")
	}
	alias := e.Source()
	revised, err := alias.Apply(result.Patch)
	if err != nil || revised.Text != "original source\n" {
		t.Fatalf("the original source could not apply its patch: %+v, %v", revised, err)
	}
	if e.Source().Read() != revised {
		t.Fatal("a copied source handle advanced independently")
	}
}

func TestAroundKeepsWritebackBoundToTheCheckedRevision(t *testing.T) {
	e, ctx := engine(t, "  original  ")
	original := e.Source().Read()
	const edited = "the next edit"
	const trace = "edit during around"
	install(t, ctx, e, "editing-wrapper", framehost.Offer("edit", e.Contracts().Around).Value(buildcheck.AroundMetadata{Name: "edit", Order: 20}, buildcheck.Around(func(ctx context.Context, _ buildcheck.SourceRevision, next buildcheck.Next) (buildcheck.Report, error) {
		report, err := next(ctx)
		e.Source().Replace(edited)
		report.Trace = append(report.Trace, trace)
		return report, err
	})))
	result, err := e.Run(ctx)
	if err != nil || !slices.Contains(result.Trace, trace) {
		t.Fatalf("around work did not finish: %+v, %v", result, err)
	}
	if result.Source != original || result.Patch.ExpectedRevision() != original.Revision {
		t.Errorf("check assigned its formatter output to a different revision: %+v", result)
	}
	if _, err := e.Source().Apply(result.Patch); !errors.Is(err, buildcheck.ErrStaleRevision) {
		t.Fatalf("old formatter output replaced a newer source: %v", err)
	}
	if e.Source().Read().Text != edited {
		t.Fatal("the source lost the newer edit")
	}
}

func TestAroundCannotTurnRequiredFailureIntoSuccess(t *testing.T) {
	e, ctx := engine(t, "input")
	failure := errors.New("original required check failed")
	install(t, ctx, e, "required-check", framehost.Offer("required", e.Contracts().Analyzers).Value(buildcheck.AnalyzerMetadata{Name: "required", Required: true}, buildcheck.Analyzer(func(context.Context, buildcheck.SourceRevision) ([]buildcheck.Diagnostic, error) {
		return nil, failure
	})))
	install(t, ctx, e, "observing-wrapper", framehost.Offer("observe", e.Contracts().Around).Value(buildcheck.AroundMetadata{Name: "observe", Order: 20}, buildcheck.Around(func(ctx context.Context, _ buildcheck.SourceRevision, next buildcheck.Next) (buildcheck.Report, error) {
		report, _ := next(ctx)
		return report, nil
	})))
	result, err := e.Run(ctx)
	if !errors.Is(err, failure) || result.Patch != (buildcheck.Patch{}) {
		t.Fatalf("wrapper concluded a failed check as success: %+v, %v", result, err)
	}
}

func TestOptionalFailureIsCollectedAndRequiredFailureJoinsCancellation(t *testing.T) {
	e, ctx := engine(t, "input")
	optionalFailure := errors.New("optional diagnostic unavailable")
	install(t, ctx, e, "optional", framehost.Offer("optional", e.Contracts().Analyzers).Value(buildcheck.AnalyzerMetadata{Name: "optional"}, buildcheck.Analyzer(func(context.Context, buildcheck.SourceRevision) ([]buildcheck.Diagnostic, error) {
		return nil, optionalFailure
	})))
	result, err := e.Run(ctx)
	if err != nil || len(result.Failures) != 1 || !strings.Contains(result.Failures[0], optionalFailure.Error()) {
		t.Fatalf("optional policy: %+v %v", result, err)
	}
	requiredFailure := errors.New("required analyzer failed")
	joined := make(chan struct{})
	install(t, ctx, e, "required", framehost.Offer("required", e.Contracts().Analyzers).Value(buildcheck.AnalyzerMetadata{Name: "required", Required: true}, buildcheck.Analyzer(func(context.Context, buildcheck.SourceRevision) ([]buildcheck.Diagnostic, error) {
		return nil, requiredFailure
	})),

		framehost.Offer("cancelled", e.Contracts().Analyzers).Value(buildcheck.AnalyzerMetadata{Name: "cancelled"}, buildcheck.Analyzer(func(ctx context.Context, _ buildcheck.SourceRevision) ([]buildcheck.Diagnostic, error) {
			<-ctx.Done()
			close(joined)
			return nil, ctx.Err()
		})),
	)
	if _, err := e.Run(ctx); !errors.Is(err, requiredFailure) {
		t.Fatalf("required policy: %v", err)
	}
	select {
	case <-joined:
	default:
		t.Fatal("Run returned before an analyzer joined")
	}
}

func TestAroundContinuationCannotEscapeOrRunTwice(t *testing.T) {
	e, ctx := engine(t, "input")
	var saved buildcheck.Next
	install(t, ctx, e, "around-owner", framehost.Offer("guard", e.Contracts().Around).Value(buildcheck.AroundMetadata{Name: "guard", Order: 20}, buildcheck.Around(func(ctx context.Context, _ buildcheck.SourceRevision, next buildcheck.Next) (buildcheck.Report, error) {
		saved = next
		result, err := next(ctx)
		if err != nil {
			return result, err
		}
		if _, err := next(ctx); err == nil {
			return result, errors.New("continuation ran twice")
		}
		return result, nil
	})))
	if _, err := e.Run(ctx); err != nil {
		t.Fatal(err)
	}
	if saved == nil {
		t.Fatal("around was not selected")
	}
	if _, err := saved(ctx); err == nil {
		t.Fatal("continuation escaped its original call")
	}
}
