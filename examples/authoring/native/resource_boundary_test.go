package native

import (
	"context"
	"errors"
	"io"
	"os"
	"runtime"
	"testing"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go"
	framehost "github.com/Tangerg/frame/sdk/go/host"
)

func TestUnlinkedViewReleasesItsOriginalFileAndProviders(t *testing.T) {
	workbench, _, output, reference, ctx := authorWorkbench(t)
	prepared, err := workbench.Prepare(ctx)
	testcheck.NoError(t, err)
	view, err := prepared.Acquire(ctx, authorOwner(t), reference)
	testcheck.NoError(t, err)
	testcheck.NoError(t, os.Remove(view.resource.file.Name()))
	if err := view.Close(ctx); err != nil {
		t.Fatalf("already absent path prevented release: %v", err)
	}
	if _, err := view.resource.file.Stat(); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("original file descriptor remained open: %v", err)
	}
	if err := workbench.Host().Uninstall(ctx, Installation); err != nil {
		t.Fatalf("released file retained its providers: %v", err)
	}
	testcheck.NoError(t, workbench.Host().WaitRetired(ctx, Installation))
	assertDirectoryEmpty(t, output)
}

func TestViewReaderRejectsItsFencedOriginalGrant(t *testing.T) {
	previous := runtime.GOMAXPROCS(1)
	defer runtime.GOMAXPROCS(previous)
	workbench, _, _, reference, ctx := authorWorkbench(t)
	prepared, err := workbench.Prepare(ctx)
	testcheck.NoError(t, err)
	view, err := prepared.Acquire(ctx, authorOwner(t), reference)
	testcheck.NoError(t, err)
	workbench.Host().Admission().FenceScope(workbench.scope.ID())
	called := false
	err = view.WithReader(ctx, func(context.Context, io.Reader) error { called = true; return nil })
	if called || !errors.Is(err, framehost.ErrFenced) && !errors.Is(err, frame.ErrClosed) {
		t.Fatalf("fenced grant reached a new reader: called=%v, %v", called, err)
	}
}
