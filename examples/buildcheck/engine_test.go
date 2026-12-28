package buildcheck_test

import (
	"context"
	"errors"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Tangerg/frame/examples/buildcheck"
	"github.com/Tangerg/frame/internal/testcheck"
	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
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
		testcheck.Check(t, e.Close(closeCtx))
	})
	return e, ctx
}

func install(t *testing.T, ctx context.Context, e buildcheck.Engine, id string, exports ...frame.ExportValue) {
	t.Helper()
	declarations := make([]frame.ExportDeclaration, 0, len(exports))
	for _, export := range exports {
		declarations = append(declarations, frame.ExportDeclaration{Name: export.Name, Contract: export.Contract})
	}
	plugin, err := frame.Define(frame.Definition{Revision: framevalue.Hash([]byte(id)), Units: []frame.Unit{{Declaration: frame.UnitDeclaration{ID: "main", Profile: frame.NativeGo, Exports: declarations}, Setup: func(context.Context, frame.Setup) ([]frame.ExportValue, error) { return exports, nil }}}})
	testcheck.NoError(t, err)
	_, err = e.Host().Install(ctx, framehost.InstallationConfig{ID: frame.InstallationID(id), Plugin: plugin, Enabled: true})
	testcheck.NoError(t, err)
	roots := make([]frame.ExportRef, 0, len(exports))
	for _, export := range exports {
		roots = append(roots, frame.ExportRef{InstallationID: frame.InstallationID(id), Release: plugin.Revision(), UnitID: "main", Export: export.Name, Contract: export.Contract})
	}
	plan, err := e.Host().Plan(ctx, framehost.PlanRequest{Roots: roots})
	testcheck.NoError(t, err)
	_, err = e.Host().Activate(ctx, plan)
	testcheck.NoError(t, err)
}

func TestConsumerComposesPassesDiagnosticsFormatterAndAround(t *testing.T) {
	e, ctx := engine(t, "  TODO hello  ")
	result, err := e.Run(ctx)
	testcheck.NoError(t, err)
	testcheck.Equal(t, result.Output, "compiled(TODO hello)", "sequential passes")
	if !slices.Equal(result.Trace, []string{"trace:enter", "pass:normalize", "pass:emit", "trace:leave"}) {
		t.Fatalf("frozen around/pass order: %v", result.Trace)
	}
	if len(result.Diagnostics) != 1 || result.Diagnostics[0].Analyzer != "todo" {
		t.Fatalf("parallel diagnostics: %+v", result.Diagnostics)
	}
	if result.Patch.Text() != "TODO hello\n" || result.Patch.ExpectedRevision() != 1 {
		t.Fatalf("exclusive formatter: %+v", result.Patch)
	}
	_, err = e.Source().Apply(result.Patch)
	testcheck.NoError(t, err)
}

func TestParallelAnalysisAndRevisionSafeWriteback(t *testing.T) {
	e, ctx := engine(t, "R1")
	started := make(chan string, 2)
	release := make(chan struct{})
	var exports []frame.ExportValue
	for _, name := range []string{"left", "right"} {
		exports = append(exports, frame.Offer(name, e.Contracts().Analyzers).Value(buildcheck.AnalyzerMetadata{Name: name, Required: true}, buildcheck.Analyzer(func(ctx context.Context, source buildcheck.SourceRevision) ([]buildcheck.Diagnostic, error) {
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
		testcheck.Await(t, ctx, started, "analyzers did not run concurrently")
	}
	e.Source().Replace("R2")
	close(release)
	result := <-done
	if result.err != nil {
		t.Fatal(result.err)
	}
	_, err := e.Source().Apply(result.result.Patch)
	testcheck.ErrorIs(t, err, buildcheck.ErrStaleRevision, "R1 overwrote R2")
	testcheck.Equal(t, e.Source().Read().Text, "R2", "source owner lost the newer revision")
}

func TestFormatterPatchCannotWriteAnotherSourceAtTheSameRevision(t *testing.T) {
	e, ctx := engine(t, "  original source  ")
	other := buildcheck.NewSource("another source")
	original := other.Read()
	result, err := e.Run(ctx)
	testcheck.NoError(t, err)
	_, err = other.Apply(result.Patch)
	testcheck.ErrorIs(t, err, buildcheck.ErrStaleRevision, "another source accepted the patch at the same revision")
	testcheck.Equal(t, other.Read(), original, "a foreign patch changed the other source")
	revised, err := e.Source().Apply(result.Patch)
	if err != nil || revised.Text != "original source\n" {
		t.Fatalf("the original source could not apply its patch: %+v, %v", revised, err)
	}
}

func TestAroundKeepsWritebackBoundToTheCheckedRevision(t *testing.T) {
	e, ctx := engine(t, "  original  ")
	original := e.Source().Read()
	const edited = "the next edit"
	const trace = "edit during around"
	install(t, ctx, e, "editing-wrapper", frame.Offer("edit", e.Contracts().Around).Value(buildcheck.AroundMetadata{Name: "edit", Order: 20}, buildcheck.Around(func(ctx context.Context, _ buildcheck.SourceRevision, next buildcheck.Next) (buildcheck.Report, error) {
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
	_, err = e.Source().Apply(result.Patch)
	testcheck.ErrorIs(t, err, buildcheck.ErrStaleRevision, "old formatter output replaced a newer source")
	testcheck.Equal(t, e.Source().Read().Text, edited, "the source lost the newer edit")
}

func TestAroundCannotTurnRequiredFailureIntoSuccess(t *testing.T) {
	e, ctx := engine(t, "input")
	failure := errors.New("original required check failed")
	install(t, ctx, e, "required-check", frame.Offer("required", e.Contracts().Analyzers).Value(buildcheck.AnalyzerMetadata{Name: "required", Required: true}, buildcheck.Analyzer(func(context.Context, buildcheck.SourceRevision) ([]buildcheck.Diagnostic, error) {
		panic(failure)
	})))
	install(t, ctx, e, "observing-wrapper", frame.Offer("observe", e.Contracts().Around).Value(buildcheck.AroundMetadata{Name: "observe", Order: 20}, buildcheck.Around(func(ctx context.Context, _ buildcheck.SourceRevision, next buildcheck.Next) (buildcheck.Report, error) {
		report, _ := next(ctx)
		return report, nil
	})))
	result, err := e.Run(ctx)
	if !errors.Is(err, failure) || !errors.Is(err, frame.ErrCallbackPanic) || result.Patch != (buildcheck.Patch{}) {
		t.Fatalf("wrapper concluded a failed check as success: %+v, %v", result, err)
	}
	testcheck.Equal(t, strings.Count(err.Error(), failure.Error()), 1, "batch cancellation repeated the original failure")
}

func TestOptionalFailureIsCollectedAndRequiredFailureJoinsCancellation(t *testing.T) {
	e, ctx := engine(t, "input")
	optionalFailure := errors.New("optional diagnostic unavailable")
	exits := buildcheck.Analyzer(func(context.Context, buildcheck.SourceRevision) ([]buildcheck.Diagnostic, error) {
		runtime.Goexit()
		return nil, nil
	})
	install(t, ctx, e, "optional",
		frame.Offer("optional", e.Contracts().Analyzers).Value(buildcheck.AnalyzerMetadata{Name: "optional"}, buildcheck.Analyzer(func(context.Context, buildcheck.SourceRevision) ([]buildcheck.Diagnostic, error) {
			return nil, optionalFailure
		})),
		frame.Offer("exit", e.Contracts().Analyzers).Value(buildcheck.AnalyzerMetadata{Name: "exit"}, exits))
	result, err := e.Run(ctx)
	want := []string{"exit: " + frame.ErrCallbackExited.Error(), "optional: " + optionalFailure.Error()}
	if err != nil || !slices.Equal(result.Failures, want) || result.Patch.Text() != "input\n" {
		t.Fatalf("optional policy: %+v %v", result, err)
	}
	requiredFailure := errors.New("required analyzer failed")
	joined := make(chan struct{})
	install(t, ctx, e, "required",
		frame.Offer("required", e.Contracts().Analyzers).Value(buildcheck.AnalyzerMetadata{Name: "required", Required: true}, buildcheck.Analyzer(func(context.Context, buildcheck.SourceRevision) ([]buildcheck.Diagnostic, error) {
			return nil, requiredFailure
		})),
		frame.Offer("abandoned", e.Contracts().Analyzers).Value(buildcheck.AnalyzerMetadata{Name: "abandoned", Required: true}, exits),
		frame.Offer("cancelled", e.Contracts().Analyzers).Value(buildcheck.AnalyzerMetadata{Name: "cancelled"}, buildcheck.Analyzer(func(ctx context.Context, _ buildcheck.SourceRevision) ([]buildcheck.Diagnostic, error) {
			<-ctx.Done()
			close(joined)
			return nil, ctx.Err()
		})),
	)
	result, err = e.Run(ctx)
	testcheck.ErrorIs(t, err, requiredFailure, "required policy")
	testcheck.ErrorIs(t, err, frame.ErrCallbackExited, "abandoned required analyzer")
	if result.Patch != (buildcheck.Patch{}) {
		t.Fatalf("required failures: %+v, %v", result, err)
	}
	select {
	case <-joined:
	default:
		t.Fatal("Run returned before an analyzer joined")
	}
}

func TestAroundCannotDiscardAnInterruptedPass(t *testing.T) {
	e, ctx := engine(t, "input")
	wrapper := buildcheck.Around(func(ctx context.Context, _ buildcheck.SourceRevision, next buildcheck.Next) (buildcheck.Report, error) {
		done := make(chan struct{})
		go func() {
			defer close(done)
			_, _ = next(ctx)
		}()
		<-done
		return buildcheck.Report{}, nil
	})
	pass := buildcheck.CompilerPass(func(context.Context, string) (string, error) {
		runtime.Goexit()
		return "", nil
	})
	install(t, ctx, e, "abandon",
		frame.Offer("outer", e.Contracts().Around).Value(buildcheck.AroundMetadata{Name: "guard", Order: 30}, wrapper),
		frame.Offer("pass", e.Contracts().Passes).Value(buildcheck.PassMetadata{Stage: "abandon", Order: 40}, pass))
	result, err := e.Run(ctx)
	if !errors.Is(err, frame.ErrCallbackExited) || result.Patch != (buildcheck.Patch{}) {
		t.Fatalf("lost interrupted continuation: %+v %v", result, err)
	}
}

func TestAroundContinuationCannotEscapeOrRunTwice(t *testing.T) {
	e, ctx := engine(t, "input")
	var saved buildcheck.Next
	install(t, ctx, e, "around-owner", frame.Offer("guard", e.Contracts().Around).Value(buildcheck.AroundMetadata{Name: "guard", Order: 20}, buildcheck.Around(func(ctx context.Context, _ buildcheck.SourceRevision, next buildcheck.Next) (buildcheck.Report, error) {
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
	_, err := e.Run(ctx)
	testcheck.NoError(t, err)
	if saved == nil {
		t.Fatal("around was not selected")
	}
	_, err = saved(ctx)
	testcheck.Error(t, err, "continuation escaped its original call")
}

func TestAroundContinuationKeepsItsOriginalRemainderAfterPointChanges(t *testing.T) {
	e, ctx := engine(t, "input")
	entered, resume := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(resume) })
	defer release()
	var first atomic.Bool
	install(t, ctx, e, "blocking-wrapper", frame.Offer("outer", e.Contracts().Around).Value(buildcheck.AroundMetadata{Name: "outer", Order: -100}, buildcheck.Around(func(ctx context.Context, _ buildcheck.SourceRevision, next buildcheck.Next) (buildcheck.Report, error) {
		if first.CompareAndSwap(false, true) {
			close(entered)
			select {
			case <-resume:
			case <-ctx.Done():
				return buildcheck.Report{}, ctx.Err()
			}
		}
		return next(ctx)
	})))
	marked := func(mark string) buildcheck.Around {
		return func(ctx context.Context, _ buildcheck.SourceRevision, next buildcheck.Next) (buildcheck.Report, error) {
			result, err := next(ctx)
			result.Trace = append(result.Trace, mark)
			return result, err
		}
	}
	var instanceID string
	plugin, err := frame.Define(frame.Definition{Revision: framevalue.Hash([]byte("mutable-around")), Units: []frame.Unit{{
		Declaration: frame.UnitDeclaration{ID: "main", Profile: frame.NativeGo, Exports: []frame.ExportDeclaration{{Name: "tail", Contract: e.Contracts().Around.Ref()}}},
		Setup: func(_ context.Context, setup frame.Setup) ([]frame.ExportValue, error) {
			instanceID = setup.InstanceID()
			return []frame.ExportValue{frame.Offer("tail", e.Contracts().Around).Value(buildcheck.AroundMetadata{Name: "tail", Order: 20}, marked("original remainder"))}, nil
		},
	}}})
	testcheck.NoError(t, err)
	_, err = e.Host().Install(ctx, framehost.InstallationConfig{ID: "mutable-around", Plugin: plugin, Enabled: true})
	testcheck.NoError(t, err)
	root := frame.ExportRef{InstallationID: "mutable-around", Release: plugin.Revision(), UnitID: "main", Export: "tail", Contract: e.Contracts().Around.Ref()}
	plan, err := e.Host().Plan(ctx, framehost.PlanRequest{Roots: []frame.ExportRef{root}})
	testcheck.NoError(t, err)
	_, err = e.Host().Activate(ctx, plan)
	testcheck.NoError(t, err)
	type outcome struct {
		result buildcheck.Result
		err    error
	}
	finished := make(chan outcome, 1)
	go func() { result, err := e.Run(ctx); finished <- outcome{result, err} }()
	testcheck.Await(t, ctx, entered, "around did not reach its original admitted call")
	snapshot, err := e.Host().Snapshot(ctx, "", e.Contracts().Around.Ref())
	testcheck.NoError(t, err)
	candidates, err := framehost.Candidates(snapshot, e.Contracts().Around)
	testcheck.NoError(t, err)
	var originalID string
	for _, candidate := range candidates {
		if candidate.Source() == root {
			originalID = candidate.ID()
		}
	}
	if originalID == "" {
		t.Fatal("original remainder was not published")
	}
	testcheck.NoError(t, e.Host().Withdraw(ctx, originalID))
	request, err := e.Host().PreparePublication(ctx, instanceID, frame.Offer("tail", e.Contracts().Around).Value(buildcheck.AroundMetadata{Name: "tail", Order: 20}, marked("new remainder")))
	testcheck.NoError(t, err)
	_, err = e.Host().Publish(ctx, request)
	testcheck.NoError(t, err)
	release()
	firstResult := <-finished
	if firstResult.err != nil || !slices.Contains(firstResult.result.Trace, "original remainder") || slices.Contains(firstResult.result.Trace, "new remainder") {
		t.Fatalf("next was redirected by a later Point publication: %+v, %v", firstResult.result, firstResult.err)
	}
	secondResult, err := e.Run(ctx)
	if err != nil || !slices.Contains(secondResult.Trace, "new remainder") || slices.Contains(secondResult.Trace, "original remainder") {
		t.Fatalf("fresh invocation did not capture the replacement: %+v, %v", secondResult, err)
	}
}
