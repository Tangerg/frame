package buildcheck

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/Tangerg/frame"
	framehost "github.com/Tangerg/frame/host"
)

func execute(ctx context.Context, source SourceRevision, passes []framehost.Member[PassMetadata, CompilerPass], analyzers []framehost.Member[AnalyzerMetadata, Analyzer], formatter Formatter, around []framehost.Member[AroundMetadata, Around]) (Result, error) {
	var patch Patch
	run := Next(func(ctx context.Context) (Report, error) {
		report, err := check(ctx, source, passes, analyzers)
		if err != nil {
			return report, err
		}
		text, err := formatter(ctx, source.Text)
		if err == nil {
			patch = Patch{ExpectedRevision: source.Revision, Text: text}
		}
		return report, err
	})
	for i := len(around) - 1; i >= 0; i-- {
		run = wrap(source, around[i].Value, run)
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
			return report, fmt.Errorf("buildcheck: %s pass: %w", pass.Metadata.Stage, err)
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
	returned := false
	defer func() {
		c.mu.Lock()
		c.next = nil
		original := c.original
		c.mu.Unlock()
		if !returned || err != nil {
			cancel(err)
		}
		if original == nil {
			if returned && err == nil {
				err = errors.New("buildcheck: around contract requires one continuation")
			}
			return
		}
		<-original.done
		if original.failure != nil && !errors.Is(err, original.failure) {
			err = errors.Join(err, original.failure)
		}
	}()
	report, err = wrapper(c.owner, source, c.call)
	returned = true
	return report, err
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
	defer func() {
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
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	type outcome struct {
		diagnostics []Diagnostic
		err         error
	}
	results := make([]outcome, len(analyzers))
	var joined sync.WaitGroup
	for i, analyzer := range analyzers {
		results[i].err = errors.New("buildcheck: analyzer exited without returning")
		joined.Add(1)
		go func() {
			defer func() {
				if analyzer.Metadata.Required && results[i].err != nil {
					cancel(results[i].err)
				}
				joined.Done()
			}()
			results[i].diagnostics, results[i].err = analyzer.Value(ctx, source)
		}()
	}
	joined.Wait()
	var diagnostics []Diagnostic
	var failures []string
	var required []error
	for i, result := range results {
		if result.err != nil {
			if analyzers[i].Metadata.Required {
				required = append(required, fmt.Errorf("buildcheck: analyzer %s: %w", analyzers[i].Metadata.Name, result.err))
			} else {
				failures = append(failures, analyzers[i].Metadata.Name+": "+result.err.Error())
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

func definitionExports(id framehost.InstallationID, plugin *framehost.Plugin) []framehost.ExportRef {
	var exports []framehost.ExportRef
	for _, unit := range plugin.Units() {
		for _, export := range unit.Exports {
			exports = append(exports, framehost.ExportRef{InstallationID: id, Release: plugin.Revision(), UnitID: unit.ID, Export: export.Name, Contract: export.Contract})
		}
	}
	return exports
}
