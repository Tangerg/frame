package host_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"testing/synctest"

	"github.com/Tangerg/frame/sdk/go"
	framehost "github.com/Tangerg/frame/sdk/go/host"
)

func TestInstallationRefusalRetainsTheUseAndItsOriginalProvider(t *testing.T) {
	synctest.Test(t, testInstallationRefusalAndRetirement)
}

func testInstallationRefusalAndRetirement(t *testing.T) {
	ctx := testContext(t)
	host := testHost(t, framehost.Config{})
	input, _ := framehost.NewContract[string]("test.provider", "1")
	output, _ := framehost.NewContract[string]("test.consumer", "1")
	if err := host.Register(input, output); err != nil {
		t.Fatal(err)
	}
	var providerID, consumerID string
	providerPlugin := installNative(t, host, "provider", framehost.Unit{
		Declaration: framehost.UnitDeclaration{
			ID: "main", Profile: framehost.NativeGo,
			Exports: []framehost.ExportDeclaration{{Name: "input", Contract: input.Ref()}},
		},
		Setup: func(_ context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
			providerID = setup.InstanceID()
			return []framehost.ExportValue{framehost.Export("input", input).Value("provider")}, nil
		},
	})
	provider := source("provider", providerPlugin, "main", "input", input.Ref())
	const resource = "consumer connection"
	var connection frame.ResourceHandle
	t.Cleanup(func() {
		if connection.Valid() {
			_ = connection.ConfirmReleased(nil)
		}
	})
	consumer := installNative(t, host, "consumer", framehost.Unit{
		Declaration: framehost.UnitDeclaration{
			ID: "main", Profile: framehost.NativeGo,
			Imports: []framehost.ImportDeclaration{{Slot: "input", Contract: input.Ref()}},
			Exports: []framehost.ExportDeclaration{{Name: "output", Contract: output.Ref()}},
		},
		Setup: func(_ context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
			consumerID = setup.InstanceID()
			value, err := framehost.Required("input", input).Get(setup)
			if err != nil {
				return nil, err
			}
			connection, err = setup.Own(frame.Resource{
				Name: resource,
				Close: func(context.Context) (frame.ReleaseState, error) {
					return frame.ResourceUnconfirmed, nil
				},
			})
			return []framehost.ExportValue{framehost.Export("output", output).Value(value)}, err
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
	observe := func(id string) framehost.InstanceObservation {
		t.Helper()
		for _, observation := range host.Observations() {
			if observation.ID == id {
				return observation
			}
		}
		t.Fatalf("lost original instance %s", id)
		return framehost.InstanceObservation{}
	}
	if observation := observe(consumerID); !slices.Equal(observation.Uses, []string{use.ID()}) {
		t.Fatalf("consumer lost its original Use: %+v", observation)
	}
	if err := host.Retire(ctx, provider.InstallationID); err != nil {
		t.Fatal(err)
	}
	if _, err := use.Close(ctx); err != nil {
		t.Fatal(err)
	}
	synctest.Wait()
	held := observe(providerID)
	if held.State != framehost.Draining || held.Close != nil || !slices.Equal(held.ConsumerInstances, []string{consumerID}) {
		t.Fatalf("provider lost the consumer that still holds it: %+v", held)
	}
	expected, ok := host.Installation(provider.InstallationID)
	if !ok {
		t.Fatal("retirement removed the installation")
	}
	config := framehost.InstallationConfig{ID: expected.ID, Plugin: providerPlugin, Configuration: expected.Configuration, Enabled: expected.Enabled}
	if retiring, err := host.Update(ctx, expected, config); err != nil || len(retiring) != 0 {
		t.Fatalf("no-op claimed original retirements: %v, %v", retiring, err)
	}
	config.Configuration = []byte("new configuration")
	retiring, err := host.Update(ctx, expected, config)
	want := []string{providerID, consumerID}
	slices.Sort(want)
	if err != nil || !slices.Equal(retiring, want) {
		t.Fatalf("committed update lost its original retirements: %v, %v", retiring, err)
	}
	synctest.Wait()
	waiting := observe(consumerID)
	if waiting.State != framehost.Closing || waiting.Close == nil || waiting.Close.Released ||
		!slices.Equal(waiting.Close.Pending, []string{resource}) || observe(consumerID).Close.ID != waiting.Close.ID {
		t.Fatalf("consumer lost its original exit evidence: %+v", waiting)
	}
	if err := connection.ConfirmReleased(nil); err != nil {
		t.Fatal(err)
	}
	for _, id := range retiring {
		if err := host.WaitInstanceRetired(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	if conflict.Dependency() != provider.ReleaseRef || conflict.Binding().Roots[0] != root {
		t.Fatal("provider retirement rewrote an earlier refusal")
	}
}
