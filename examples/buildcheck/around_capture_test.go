package buildcheck_test

import (
	"context"
	"slices"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/Tangerg/frame/examples/buildcheck"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	"github.com/Tangerg/frame/sdk/go/value"
)

func TestAroundContinuationKeepsItsOriginalRemainderAfterPointChanges(t *testing.T) {
	e, ctx := engine(t, "input")
	entered, resume := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(resume) })
	defer release()
	var first atomic.Bool
	install(t, ctx, e, "blocking-wrapper", framehost.Offer("outer", e.Contracts().Around).Value(buildcheck.AroundMetadata{Name: "outer", Order: -100}, buildcheck.Around(func(ctx context.Context, _ buildcheck.SourceRevision, next buildcheck.Next) (buildcheck.Report, error) {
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
	plugin, err := framehost.Define(framehost.Definition{Revision: value.Hash([]byte("mutable-around")), Units: []framehost.Unit{{
		Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo, Exports: []framehost.ExportDeclaration{{Name: "tail", Contract: e.Contracts().Around.Ref()}}},
		Setup: func(_ context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
			instanceID = setup.InstanceID()
			return []framehost.ExportValue{framehost.Offer("tail", e.Contracts().Around).Value(buildcheck.AroundMetadata{Name: "tail", Order: 20}, marked("original remainder"))}, nil
		},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Host().Install(ctx, framehost.InstallationConfig{ID: "mutable-around", Plugin: plugin, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	root := framehost.ExportRef{InstallationID: "mutable-around", Release: plugin.Revision(), UnitID: "main", Export: "tail", Contract: e.Contracts().Around.Ref()}
	if _, err := e.Host().Activate(ctx, root); err != nil {
		t.Fatal(err)
	}
	type outcome struct {
		result buildcheck.Result
		err    error
	}
	finished := make(chan outcome, 1)
	go func() { result, err := e.Run(ctx); finished <- outcome{result, err} }()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("around did not reach its original admitted call")
	}
	snapshot, err := e.Host().Snapshot(ctx, e.Contracts().Around.Ref())
	if err != nil {
		t.Fatal(err)
	}
	candidates, err := framehost.Candidates(snapshot, e.Contracts().Around)
	if err != nil {
		t.Fatal(err)
	}
	var originalID string
	for _, candidate := range candidates {
		if candidate.Source() == root {
			originalID = candidate.ID()
		}
	}
	if originalID == "" {
		t.Fatal("original remainder was not published")
	}
	if err := e.Host().Withdraw(ctx, originalID); err != nil {
		t.Fatal(err)
	}
	request, err := e.Host().PreparePublication(ctx, instanceID, framehost.Offer("tail", e.Contracts().Around).Value(buildcheck.AroundMetadata{Name: "tail", Order: 20}, marked("new remainder")))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Host().Publish(ctx, "replace-tail", request); err != nil {
		t.Fatal(err)
	}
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
