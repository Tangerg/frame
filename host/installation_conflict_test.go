package host_test

import (
	"context"
	"errors"
	"testing"

	framehost "github.com/Tangerg/frame/host"
)

func TestInstallationRefusalRetainsTheUseAndItsOriginalProvider(t *testing.T) {
	ctx := testContext(t)
	host := testHost(t, framehost.Config{})
	input, _ := framehost.NewContract[string]("test.provider", "1")
	output, _ := framehost.NewContract[string]("test.consumer", "1")
	if err := host.Register(input, output); err != nil {
		t.Fatal(err)
	}
	provider := optionalExport(t, host, input, "provider")
	consumer := installNative(t, host, "consumer", framehost.Unit{
		Declaration: framehost.UnitDeclaration{
			ID: "main", Profile: framehost.NativeGo,
			Imports: []framehost.ImportDeclaration{{Slot: "input", Contract: input.Ref()}},
			Exports: []framehost.ExportDeclaration{{Name: "output", Contract: output.Ref()}},
		},
		Setup: func(_ context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
			value, err := framehost.Import(setup, "input", input)
			return []framehost.ExportValue{framehost.Provide("output", output, value)}, err
		},
	})
	root := source("consumer", consumer, "main", "output", output.Ref())
	plan, err := host.Plan(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	owner, scope := ownerAndScope(t, host)
	use, err := host.Acquire(ctx, plan, framehost.UseConfig{Owner: owner, Scope: scope})
	if err != nil {
		t.Fatal(err)
	}
	refused := host.Uninstall(ctx, provider.InstallationID)
	conflict, found := errors.AsType[*framehost.InstallationUseConflict](refused)
	if !found || !errors.Is(refused, framehost.ErrInUse) || framehost.InstallationConclusion(refused) != framehost.NotCommitted {
		t.Fatalf("expected refusal with original Use evidence, got %v", refused)
	}
	if conflict.UseID() != use.ID() || conflict.Dependency() != provider.ReleaseRef {
		t.Fatalf("refusal lost its original dependency: %v", refused)
	}
	binding := conflict.Binding()
	binding.Roots[0] = framehost.ExportRef{}
	if conflict.Binding().Roots[0] != root {
		t.Fatal("editing a diagnostic projection changed the captured binding")
	}
	if _, err := use.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if err := host.Uninstall(ctx, provider.InstallationID); err != nil {
		t.Fatal(err)
	}
	if err := host.WaitRetired(ctx, provider.InstallationID); err != nil {
		t.Fatal(err)
	}
	if conflict.Dependency() != provider.ReleaseRef || conflict.Binding().Roots[0] != root {
		t.Fatal("provider retirement rewrote an earlier refusal")
	}
}
