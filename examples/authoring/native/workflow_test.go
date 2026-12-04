package native

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/Tangerg/frame/examples/document"
	"github.com/Tangerg/frame/sdk/go"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	"github.com/Tangerg/frame/sdk/go/value"
)

func TestAuthoredViewCopiesKeepTheOriginalFileOwner(t *testing.T) {
	workbench, _, output, reference, ctx := authorWorkbench(t)
	prepared, err := workbench.Prepare(ctx)
	if err != nil {
		t.Fatal(err)
	}
	owner := authorOwner(t)
	view, err := prepared.Acquire(ctx, owner, reference)
	if err != nil {
		t.Fatal(err)
	}
	copied := *view
	*view = View{}
	if err := copied.WithReader(ctx, func(_ context.Context, reader io.Reader) error {
		content, err := io.ReadAll(reader)
		if err == nil && string(content) != copied.Report().Converted.HTML {
			return errors.New("copied view lost its original content")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if outcome, err := owner.Close(ctx); err != nil || !outcome.Released {
		t.Fatalf("original owner close: %+v, %v", outcome, err)
	}
	assertDirectoryEmpty(t, output)
	if err := copied.WithReader(ctx, func(context.Context, io.Reader) error {
		t.Fatal("copy read a released resource")
		return nil
	}); !errors.Is(err, frame.ErrClosed) {
		t.Fatalf("copied view outlived its original Use: %v", err)
	}
}

func TestAuthoredResourceCancellationJoinsTheOriginalReader(t *testing.T) {
	workbench, _, output, reference, ctx := authorWorkbench(t)
	prepared, err := workbench.Prepare(ctx)
	if err != nil {
		t.Fatal(err)
	}
	owner := authorOwner(t)
	view, err := prepared.Acquire(ctx, owner, reference)
	if err != nil {
		t.Fatal(err)
	}
	entered, cancelled, finish := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var finishOnce sync.Once
	releaseReader := func() { finishOnce.Do(func() { close(finish) }) }
	defer releaseReader()
	result := make(chan error, 1)
	go func() {
		result <- view.WithReader(ctx, func(borrowed context.Context, reader io.Reader) error {
			close(entered)
			<-borrowed.Done()
			data, err := io.ReadAll(reader)
			if err != nil || len(data) == 0 {
				return errors.Join(errors.New("resource closed before its reader joined"), err)
			}
			close(cancelled)
			<-finish
			return context.Cause(borrowed)
		})
	}()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	cause := errors.New("author cancelled its preview")
	exit := owner.BeginClose(cause)
	select {
	case <-cancelled:
	case err := <-result:
		t.Fatalf("reader ended without original cancellation: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if exit.Outcome().Released {
		t.Fatal("owner released while its original reader was still active")
	}
	if err := view.WithReader(ctx, func(context.Context, io.Reader) error { return nil }); !errors.Is(err, frame.ErrClosed) {
		t.Fatalf("closed admission accepted a new resource reader: %v", err)
	}
	releaseReader()
	if err := <-result; !errors.Is(err, cause) {
		t.Fatalf("original cancellation cause was lost: %v", err)
	}
	if outcome, err := exit.WaitReleased(ctx); err != nil || !outcome.Released {
		t.Fatalf("original reader did not join: %+v, %v", outcome, err)
	}
	assertDirectoryEmpty(t, output)
}

func TestAuthoredMultiPointCaptureRefusesAChangedValidatorSet(t *testing.T) {
	workbench, _, output, reference, ctx := authorWorkbench(t)
	prepared, err := workbench.Prepare(ctx)
	if err != nil {
		t.Fatal(err)
	}
	point := workbench.Contracts().Validators
	addition, err := framehost.Define(framehost.Definition{Revision: value.Hash([]byte("authoring/extra-validator/1")), Units: []framehost.Unit{{
		Declaration: framehost.UnitDeclaration{ID: "validation", Profile: framehost.NativeGo, Exports: []framehost.ExportDeclaration{{Name: "extra", Contract: point.Ref()}}},
		Setup: func(context.Context, framehost.Setup) ([]framehost.ExportValue, error) {
			return []framehost.ExportValue{framehost.Offer("extra", point).Value(document.ValidatorMetadata{Name: "extra", Order: 30}, document.Validator(func(context.Context, document.Converted) ([]document.Diagnostic, error) { return nil, nil }))}, nil
		},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := workbench.Host().Install(ctx, framehost.InstallationConfig{ID: "additional-validator", Plugin: addition, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := workbench.Host().Activate(ctx, framehost.ExportRef{InstallationID: "additional-validator", Release: addition.Revision(), UnitID: "validation", Export: "extra", Contract: point.Ref()}); err != nil {
		t.Fatal(err)
	}
	if view, err := prepared.Acquire(ctx, authorOwner(t), reference); !errors.Is(err, framehost.ErrStaleBinding) || view != nil {
		t.Fatalf("stale multi-Point decision reached conversion: view=%v, %v", view, err)
	}
	assertDirectoryEmpty(t, output)
}

func TestAuthoredFileReaderRejectsAChangedSourceRevision(t *testing.T) {
	workbench, config, output, reference, ctx := authorWorkbench(t)
	prepared, err := workbench.Prepare(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(config.SourceDirectory, reference.Path), []byte("another revision"), 0600); err != nil {
		t.Fatal(err)
	}
	if view, err := prepared.Acquire(ctx, authorOwner(t), reference); !errors.Is(err, document.ErrSourceChanged) || view != nil {
		t.Fatalf("FileReader consumed a different source revision: view=%v, %v", view, err)
	}
	assertDirectoryEmpty(t, output)
	if err := workbench.Host().Uninstall(ctx, Installation); err != nil {
		t.Fatalf("failed original acquisition retained an unused binding: %v", err)
	}
}
