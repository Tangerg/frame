package browser_test

import (
	"context"
	"errors"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/Tangerg/frame/sdk/go/browser"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	"github.com/Tangerg/frame/sdk/go/value"
)

func TestOptionalSlotInPolledPlanCarriesItsAbsentContract(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "store.db"), true)
	service, err := framehost.NewContract[browser.Object]("test.optional", "1")
	if err != nil {
		t.Fatal(err)
	}
	if err := e.host.Register(service); err != nil {
		t.Fatal(err)
	}
	e.plugin, err = framehost.Define(framehost.Definition{
		Revision: value.Hash([]byte("optional-consumer")),
		Units: []framehost.Unit{{Declaration: framehost.UnitDeclaration{
			ID: "view", Profile: framehost.BrowserJS,
			Exports: []framehost.ExportDeclaration{{Name: "preview", Contract: e.first.Ref()}},
			Imports: []framehost.ImportDeclaration{{Slot: "files", Contract: service.Ref(), Optional: true}},
		}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	imports := e.start("consumer").Unit.Imports
	if len(imports) != 1 {
		t.Fatalf("polled imports: %+v", imports)
	}
	slot := imports[0]
	if slot.Slot != "files" || slot.Absent == nil || *slot.Absent != service.Ref() || slot.Local != nil || slot.Remote != nil {
		t.Fatalf("approved absence: %+v", slot)
	}
}

func TestBridgeFreshPlanPreservesPreparationPremises(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "store.db"), true)
	optional, err := framehost.NewContract[browser.Object]("test.optional", "1")
	if err != nil {
		t.Fatal(err)
	}
	if err := e.host.Register(optional); err != nil {
		t.Fatal(err)
	}
	consumer, err := framehost.Define(framehost.Definition{Revision: value.Hash([]byte("optional-browser")), Units: []framehost.Unit{{Declaration: framehost.UnitDeclaration{
		ID: "view", Profile: framehost.BrowserJS,
		Exports: []framehost.ExportDeclaration{{Name: "preview", Contract: e.first.Ref()}},
		Imports: []framehost.ImportDeclaration{{Slot: "optional", Contract: optional.Ref(), Optional: true}},
	}}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.host.Install(e.ctx, framehost.InstallationConfig{ID: "consumer", Plugin: consumer, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	e.credentials, err = e.bridge.OpenRealm(e.ctx, "prepared-realm", "0123456789abcdef0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	root := framehost.ExportRef{InstallationID: "consumer", Release: consumer.Revision(), UnitID: "view", Export: "preview", Contract: e.first.Ref()}
	plan, err := e.host.PlanWith(e.ctx, e.credentials.Realm.HostRealm(), nil, root)
	if err != nil {
		t.Fatal(err)
	}
	provider, err := framehost.Define(framehost.Definition{Revision: value.Hash([]byte("late-provider")), Units: []framehost.Unit{{Declaration: framehost.UnitDeclaration{ID: "provider", Profile: framehost.BrowserJS, Exports: []framehost.ExportDeclaration{{Name: "optional", Contract: optional.Ref()}}}}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.host.Install(e.ctx, framehost.InstallationConfig{ID: "late", Plugin: provider, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.bridge.AcquirePlan(e.ctx, e.credentials.Token, "prepared-use", plan, ""); !errors.Is(err, framehost.ErrStaleBinding) {
		t.Fatalf("browser adapter converted a fresh plan into a restored binding: %v", err)
	}
	attempts, err := e.store.Attempts(e.ctx)
	if err != nil || len(attempts) != 0 {
		t.Fatalf("stale browser plan created an execution: %+v, %v", attempts, err)
	}
}

func TestBridgeAcquiresDeclarationPlanInItsOriginalRealm(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "store.db"), true)
	execution := e.start("component")
	root := framehost.ExportRef{InstallationID: "component", Release: e.plugin.Revision(), UnitID: "view", Export: "preview", Contract: e.first.Ref()}
	plan, err := e.host.PlanWith(e.ctx, e.credentials.Realm.HostRealm(), nil, root)
	if err != nil {
		t.Fatal(err)
	}
	grant, err := e.bridge.AcquirePlan(e.ctx, e.credentials.Token, "component-use", plan, "")
	if err != nil {
		t.Fatal(err)
	}
	repeated, err := e.bridge.AcquirePlan(e.ctx, e.credentials.Token, "component-use", plan, "")
	if err != nil || repeated.ID != grant.ID || grant.Execution != execution.Execution || len(grant.Objects) != 1 {
		t.Fatalf("original plan lost its execution or repeated its grant: %+v, %+v, %v", grant, repeated, err)
	}
	if _, err := e.bridge.Prove(e.ctx, e.credentials.Token, useProof(execution, grant)); err != nil {
		t.Fatal(err)
	}
}

func TestActivateUnitOnlyDispatchesIntoTheAuthenticatedRealm(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "store.db"), true)
	original := e.start("component")
	root := original.Unit.Source
	if got, err := e.bridge.ActivateUnit(e.ctx, e.credentials.Token, root); err != nil || got != original.Execution {
		t.Fatalf("activation returned a different execution: %+v %v", got, err)
	}
	other, err := e.bridge.OpenRealm(e.ctx, "other-window", "abcdef0123456789abcdef0123456789")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := e.bridge.ActivateUnit(e.ctx, other.Token, root)
		done <- err
	}()
	poll, err := e.bridge.Poll(e.ctx, other.Token, browser.PollRequest{Wait: true})
	if err != nil || len(poll.Plans) != 1 || poll.Plans[0].Realm != other.Realm || poll.Plans[0].Execution == original.Execution {
		t.Fatalf("activation crossed Realms: %+v %v", poll, err)
	}
	if err := e.bridge.SealRealm(e.ctx, other.Token); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err == nil {
		t.Fatal("sealed activation handed off an execution")
	}
	for _, token := range []string{"invalid", other.Token} {
		if got, err := e.bridge.ActivateUnit(e.ctx, token, root); !errors.Is(err, framehost.ErrFenced) || got != (browser.Execution{}) {
			t.Fatalf("invalid credential activated a unit: %+v %v", got, err)
		}
	}
}

func TestBrowserActivationRefusesNativeRootBeforeSetup(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "store.db"), true)
	var called atomic.Bool
	plugin, err := framehost.Define(framehost.Definition{Revision: value.Hash([]byte("native")), Units: []framehost.Unit{{
		Declaration: framehost.UnitDeclaration{ID: "native", Profile: framehost.NativeGo, Exports: []framehost.ExportDeclaration{{Name: "preview", Contract: e.first.Ref()}}},
		Setup: func(context.Context, framehost.Setup) ([]framehost.ExportValue, error) {
			called.Store(true)
			return nil, errors.New("native setup dispatched")
		},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	installed, err := e.host.Install(e.ctx, framehost.InstallationConfig{ID: "native", Plugin: plugin, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	credentials, err := e.bridge.OpenRealm(e.ctx, "window", "abcdef0123456789abcdef0123456789")
	if err != nil {
		t.Fatal(err)
	}
	root := installed.Unit("native")
	if _, err := e.bridge.ActivateUnit(e.ctx, credentials.Token, root); !errors.Is(err, framehost.ErrUnavailable) {
		t.Fatalf("native activation: %v", err)
	}
	plan, err := e.host.PlanWith(e.ctx, credentials.Realm.HostRealm(), nil, root.Export("preview", e.first.Ref()))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.bridge.AcquirePlan(e.ctx, credentials.Token, "native-grant", plan, ""); !errors.Is(err, framehost.ErrUnavailable) {
		t.Fatalf("native acquisition: %v", err)
	}
	if called.Load() {
		t.Fatal("a browser root dispatched native setup")
	}
}
