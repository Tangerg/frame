package browser_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/Tangerg/frame/sdk/go/browser"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	"github.com/Tangerg/frame/sdk/go/value"
)

// routedUse acquires a Use whose single root is a native event export.
func routedUse(t *testing.T, e *bridgeEnvironment) (browser.UseGrant, browser.LocalExport) {
	t.Helper()
	event, err := framehost.NewEvent[string]("test.ping", "1")
	if err != nil {
		t.Fatal(err)
	}
	if err := e.host.Register(event); err != nil {
		t.Fatal(err)
	}
	plugin, err := framehost.Define(framehost.Definition{Revision: value.Hash([]byte("test-browser-emitter")), Units: []framehost.Unit{{Declaration: framehost.UnitDeclaration{ID: "emitter", Profile: framehost.BrowserJS, Exports: []framehost.ExportDeclaration{{Name: "ping", Contract: event.Ref()}}}}}})
	if err != nil {
		t.Fatal(err)
	}
	credentials, err := e.bridge.OpenRealm(e.ctx, "open-route", "0123456789abcdef0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	e.credentials = credentials
	if _, err := e.host.Install(e.ctx, framehost.InstallationConfig{ID: "emitter", Plugin: plugin, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	root := framehost.ExportRef{InstallationID: "emitter", Release: plugin.Revision(), UnitID: "emitter", Export: "ping", Contract: event.Ref()}
	plan, err := e.host.PlanWith(e.ctx, credentials.Realm.HostRealm(), nil, root)
	if err != nil {
		t.Fatal(err)
	}
	type acquisition struct {
		grant browser.UseGrant
		err   error
	}
	acquired := make(chan acquisition, 1)
	go func() {
		grant, err := e.bridge.AcquirePlan(e.ctx, credentials.Token, "acquire-route", plan, "")
		acquired <- acquisition{grant, err}
	}()
	local := e.pendingPlan("emitter")
	e.admit(local)
	export := browser.LocalExport{InstanceID: local.Execution.ID, Name: "ping", Contract: event.Ref()}
	report := browser.ReadyReport{OperationID: "ready:emitter", Authority: local.Authority, Realm: local.Realm, Execution: local.Execution, Objects: []browser.PreparedObject{{Object: browser.ObjectRef{Export: export, ObjectID: "emitter:ping"}}}}
	if result, err := e.bridge.Ready(e.ctx, credentials.Token, report); err != nil || result.Decision != browser.Accepted {
		t.Fatalf("ready: %+v %v", result, err)
	}
	result := <-acquired
	if result.err != nil {
		t.Fatal(result.err)
	}
	return result.grant, export
}

func (e *bridgeEnvironment) pendingPlan(installation framehost.InstallationID) browser.LocalPlan {
	e.t.Helper()
	for {
		projection, err := e.bridge.Poll(e.ctx, e.credentials.Token, browser.PollRequest{})
		if err != nil {
			e.t.Fatal(err)
		}
		for _, plan := range projection.Plans {
			if plan.Unit.Source.InstallationID == installation {
				return plan
			}
		}
		select {
		case <-e.ctx.Done():
			e.t.Fatal(e.ctx.Err())
		case <-time.After(time.Millisecond):
		}
	}
}

func TestRouteGrantsEventDeliveryWithinItsOriginalUse(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "route.db"), true)
	grant, export := routedUse(t, e)
	route, err := e.bridge.Route(e.ctx, e.credentials.Token, grant, export, export)
	if err != nil {
		t.Fatal(err)
	}
	if route.Use.ID != grant.ID {
		t.Fatalf("route changed its original Use: %+v", route)
	}
	if contract, err := e.bridge.ValidateRoute(e.ctx, e.credentials.Token, route); err != nil || contract != export.Contract {
		t.Fatalf("route contract: %+v, %v", contract, err)
	}
	response := controlReply(t, e.bridge, e.credentials.Token, "validateRoute", route)
	var approved framehost.ContractRef
	if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &approved) != nil || approved != export.Contract {
		t.Fatalf("route control response: %d %s", response.Code, response.Body)
	}
	undeclared := export
	undeclared.Name = "undeclared"
	if _, err := e.bridge.Route(e.ctx, e.credentials.Token, grant, export, undeclared); !errors.Is(err, framehost.ErrStaleBinding) {
		t.Fatalf("route outside its grant: %v", err)
	}
	forged := route
	forged.ID = "unissued"
	if _, err := e.bridge.ValidateRoute(e.ctx, e.credentials.Token, forged); !errors.Is(err, framehost.ErrStaleBinding) {
		t.Fatalf("unissued route: %v", err)
	}
	original := route
	original.Use.Objects = slices.Clone(route.Use.Objects)
	route.Use.Objects[0].ObjectID = "changed"
	if _, err := e.bridge.ValidateRoute(e.ctx, e.credentials.Token, route); !errors.Is(err, framehost.ErrStaleBinding) {
		t.Fatalf("route admitted a different object: %v", err)
	}
	if _, err := e.bridge.ValidateRoute(e.ctx, e.credentials.Token, original); err != nil {
		t.Fatalf("caller mutation changed the issued route: %v", err)
	}
	if _, err := e.bridge.Prove(e.ctx, e.credentials.Token, useProof(e.plans[0], grant)); err != nil {
		t.Fatal(err)
	}
	if _, err := e.bridge.ValidateRoute(e.ctx, e.credentials.Token, original); !errors.Is(err, framehost.ErrStaleBinding) {
		t.Fatalf("route survived its original Use: %v", err)
	}
}
