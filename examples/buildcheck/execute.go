package buildcheck

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/sdk/go"
)

func execute(ctx context.Context, base *SourceRevision, passes []framehost.Member[PassMetadata, CompilerPass], analyzers []framehost.Member[AnalyzerMetadata, Analyzer], formatter Formatter, around []framehost.Member[AroundMetadata, Around]) (Result, error) {
	source := *base
	var patch Patch
	run := Next(func(ctx context.Context) (Report, error) {
		report, err := check(ctx, source, passes, analyzers)
		if err != nil {
			return report, err
		}
		text, err := formatter(ctx, source.Text)
		if err == nil {
			patch = Patch{base: base, text: text}
		}
		return report, frame.CaptureError(err)
	})
	for _, interceptor := range slices.Backward(around) {
		run = wrap(source, interceptor.Value, run)
	}
	report, err := run(ctx)
	result := Result{Source: source, Report: report}
	if err == nil {
		result.Patch = patch
	}
	return result, err
}

func check(ctx context.Context, source SourceRevision, passes []framehost.Member[PassMetadata, CompilerPass], analyzers []framehost.Member[AnalyzerMetadata, Analyzer]) (Report, error) {
	report := Report{Output: source.Text, Diagnostics: []Diagnostic{}, Failures: []string{}, Trace: []string{}}
	for _, pass := range passes {
		if err := frame.ContextError(ctx); err != nil {
			return report, err
		}
		output, err := pass.Value(ctx, report.Output)
		if err != nil {
			return report, fmt.Errorf("buildcheck: %s pass: %w", pass.Metadata.Stage, frame.CaptureError(err))
		}
		report.Output = output
		report.Trace = append(report.Trace, "pass:"+pass.Metadata.Stage)
	}
	var err error
	report.Diagnostics, report.Failures, err = analyze(ctx, source, analyzers)
	return report, err
}

func wrap(source SourceRevision, wrapper Around, next Next) Next {
	return func(ctx context.Context) (Report, error) {
		inner, cancel := context.WithCancelCause(ctx)
		defer cancel(nil)
		gate := &continuation{next: next, owner: inner}
		return gate.around(source, wrapper, cancel)
	}
}

// continuation is the single call an around wrapper may make to the next
// stage while its own call is open. The wrapper's return joins that call, so a
// continuation can never outlive or run after the wrapper that admitted it.
type continuation struct {
	mu       sync.Mutex
	next     Next
	original *continuationCall
	owner    context.Context
}

type continuationCall struct {
	done    chan struct{}
	failure error
}

func (c *continuation) around(source SourceRevision, wrapper Around, cancel context.CancelCauseFunc) (report Report, err error) {
	err = frame.ErrCallbackExited
	defer func() {
		c.mu.Lock()
		c.next = nil
		original := c.original
		c.mu.Unlock()
		if err != nil {
			cancel(err)
		}
		if original == nil {
			if err == nil {
				err = errors.New("buildcheck: around contract requires one continuation")
			}
			return
		}
		<-original.done
		if original.failure != nil && !errors.Is(err, original.failure) {
			err = errors.Join(err, original.failure)
		}
	}()
	return wrapper(c.owner, source, c.call)
}

func (c *continuation) call(ctx context.Context) (_ Report, err error) {
	c.mu.Lock()
	next := c.next
	if next == nil {
		c.mu.Unlock()
		return Report{}, errors.New("buildcheck: continuation is once-only within its original call")
	}
	original := &continuationCall{done: make(chan struct{})}
	c.original, c.next = original, nil
	c.mu.Unlock()
	// A wrapper may run next in another goroutine and return its own report.
	// Only an actual return from next can establish success.
	err = frame.ErrCallbackExited
	defer func() {
		if recovered := recover(); recovered != nil {
			err = frame.CallbackPanicError("build continuation", recovered)
		}
		original.failure = err
		close(original.done)
	}()
	if err := frame.ContextError(ctx); err != nil {
		return Report{}, err
	}
	owned, cancel := context.WithCancelCause(ctx)
	stop := context.AfterFunc(c.owner, func() { cancel(frame.ContextError(c.owner)) })
	defer stop()
	defer cancel(nil)
	if err := frame.ContextError(c.owner); err != nil {
		return Report{}, err
	}
	if err := frame.ContextError(owned); err != nil {
		return Report{}, err
	}
	return next(owned)
}

func analyze(ctx context.Context, source SourceRevision, analyzers []framehost.Member[AnalyzerMetadata, Analyzer]) ([]Diagnostic, []string, error) {
	batch, cancel := context.WithCancel(ctx)
	defer cancel()
	type outcome struct {
		diagnostics []Diagnostic
		err         error
	}
	results := make([]outcome, len(analyzers))
	var joined sync.WaitGroup
	for i, analyzer := range analyzers {
		joined.Go(func() {
			result := &results[i]
			result.err = frame.ErrCallbackExited
			defer func() {
				if recovered := recover(); recovered != nil {
					result.err = frame.CallbackPanicError("build analyzer", recovered)
				}
				if analyzer.Metadata.Required && result.err != nil {
					cancel()
				}
			}()
			result.diagnostics, result.err = analyzer.Value(batch, source)
		})
	}
	joined.Wait()
	var diagnostics []Diagnostic
	var failures []string
	var required []error
	for i, result := range results {
		if result.err != nil {
			if analyzers[i].Metadata.Required {
				required = append(required, fmt.Errorf("buildcheck: analyzer %s: %w", analyzers[i].Metadata.Name, frame.CaptureError(result.err)))
			} else {
				failures = append(failures, analyzers[i].Metadata.Name+": "+frame.Diagnostic(result.err))
			}
			continue
		}
		diagnostics = append(diagnostics, result.diagnostics...)
	}
	slices.SortFunc(diagnostics, func(a, b Diagnostic) int {
		if a.Line != b.Line {
			return cmp.Compare(a.Line, b.Line)
		}
		return strings.Compare(a.Analyzer, b.Analyzer)
	})
	return diagnostics, failures, errors.Join(append(required, frame.ContextError(ctx))...)
}

func definitionExports(id frame.InstallationID, plugin *frame.Plugin) []frame.ExportRef {
	var exports []frame.ExportRef
	for _, declared := range plugin.Units() {
		unit := declared.Declaration
		for _, export := range unit.Exports {
			exports = append(exports, frame.ExportRef{InstallationID: id, Release: plugin.Revision(), UnitID: unit.ID, Export: export.Name, Contract: export.Contract})
		}
	}
	return exports
}
