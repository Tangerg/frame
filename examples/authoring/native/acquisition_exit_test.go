package native

import (
	"context"
	"errors"
	"testing"

	"github.com/Tangerg/frame/examples/document"
	"github.com/Tangerg/frame/internal/testcheck"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	"github.com/Tangerg/frame/sdk/go/value"
)

func TestInterruptedAcquisitionClosesItsUndeliveredUse(t *testing.T) {
	cause := errors.New("validator interrupted acquisition")
	workbench, _, output, reference, ctx := authorWorkbench(t)
	point := workbench.Contracts().Validators
	plugin, err := framehost.Define(framehost.Definition{
		Revision: value.Hash([]byte("interrupted-acquisition")),
		Units: []framehost.Unit{{
			Declaration: framehost.UnitDeclaration{ID: "validation", Profile: framehost.NativeGo, Exports: []framehost.ExportDeclaration{{Name: "interrupt", Contract: point.Ref()}}},
			Setup: func(context.Context, framehost.Setup) ([]framehost.ExportValue, error) {
				return []framehost.ExportValue{framehost.Offer("interrupt", point).Value(document.ValidatorMetadata{Name: "interrupt"}, document.Validator(func(context.Context, document.Converted) ([]document.Diagnostic, error) {
					panic(cause)
				}))}, nil
			},
		}},
	})
	testcheck.NoError(t, err)
	if _, err := workbench.Host().Install(ctx, framehost.InstallationConfig{ID: "interrupted", Plugin: plugin, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	root := framehost.ExportRef{InstallationID: "interrupted", Release: plugin.Revision(), UnitID: "validation", Export: "interrupt", Contract: point.Ref()}
	if _, err := workbench.Host().Activate(ctx, root); err != nil {
		t.Fatal(err)
	}
	prepared, err := workbench.Prepare(ctx)
	testcheck.NoError(t, err)
	owner := authorOwner(t)
	exited := make(chan any, 1)
	go func() {
		defer func() { exited <- recover() }()
		_, _ = prepared.Acquire(ctx, owner, reference)
		t.Error("acquisition swallowed the callback interruption")
	}()
	select {
	case recovered := <-exited:
		if recovered != cause {
			t.Fatalf("acquisition changed the original interruption: %v", recovered)
		}
	case <-ctx.Done():
		t.Fatal(context.Cause(ctx))
	}
	if err := workbench.Host().Uninstall(ctx, Installation); err != nil {
		t.Fatalf("acquisition without a returned View retained its original providers: %v", err)
	}
	if err := workbench.Host().Uninstall(ctx, "interrupted"); err != nil {
		t.Fatalf("acquisition retained its failed validator: %v", err)
	}
	assertDirectoryEmpty(t, output)
}
