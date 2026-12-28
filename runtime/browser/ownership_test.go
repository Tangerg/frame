package browser_test

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/runtime/browser"
	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/runtime/sqlite"
	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

func TestRefusedPreparationRetainsNoRuntimeOrRealmObligation(t *testing.T) {
	e := openBridgeEnvironment(t, sqlite.Config{Path: filepath.Join(t.TempDir(), "state.sqlite"), MaxRequestBytes: 512}, true, func(config *browser.BridgeConfig) {
		config.MaxRealms = 1
		config.MaxPending = 1
	})
	credentials, err := e.bridge.OpenRealm(e.ctx, "original", "0123456789abcdef0123456789abcdef")
	testcheck.NoError(t, err)
	e.credentials = credentials
	_, err = e.host.Install(e.ctx, framehost.InstallationConfig{ID: "refused", Plugin: e.plugin, Enabled: true})
	testcheck.NoError(t, err)
	root := frame.ExportRef{InstallationID: "refused", Release: e.plugin.Revision(), UnitID: "view", Export: "preview", Contract: e.first.Ref()}
	_, err = activate(e.ctx, e.host, framehost.PlanRequest{Realm: credentials.Realm, Roots: []frame.ExportRef{root}})
	testcheck.ErrorIs(t, err, frame.ErrCapacity, "oversized preparation was not refused")
	testcheck.ErrorIs(t, e.host.Admission().RecoveryError(), nil, "refused preparation fenced healthy admission")
	poll, err := e.bridge.Poll(e.ctx, credentials.Token, browser.PollRequest{})
	if err != nil || len(poll.Plans) != 0 || len(poll.Fences) != 0 {
		t.Fatalf("refused preparation transferred a Runtime obligation: %+v, %v", poll, err)
	}
	testcheck.NoError(t, e.bridge.SealRealm(e.ctx, credentials.Token))
	_, err = e.bridge.OpenRealm(e.ctx, "next", "1123456789abcdef0123456789abcdef")
	testcheck.ErrorIs(t, err, nil, "refused preparation retained Realm capacity")
	records, err := e.store.Attempts(e.ctx)
	if err != nil || len(records) != 0 {
		t.Fatalf("refused preparation gained durable protection: %+v, %v", records, err)
	}
}

func TestSealedEmptyRealmReturnsLiveCapacity(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "state.sqlite"), true)
	b, err := browser.NewBridge(t.Context(), browser.BridgeConfig{Host: e.host, Source: testModules{}, MaxRealms: 1})
	testcheck.NoError(t, err)
	first, err := b.OpenRealm(e.ctx, "first", "0123456789abcdef0123456789abcdef")
	testcheck.NoError(t, err)
	testcheck.NoError(t, b.SealRealm(e.ctx, first.Token))
	_, err = b.OpenRealm(e.ctx, "second", "1123456789abcdef0123456789abcdef")
	testcheck.NoError(t, err)
	if _, err = b.Snapshot(e.ctx, first.Token, nil); !errors.Is(err, framehost.ErrFenced) {
		t.Fatal(err)
	}
	_, err = b.Poll(e.ctx, first.Token, browser.PollRequest{})
	testcheck.NoError(t, err)
}

func TestSealedRealmKeepsItsPlaceUntilItsLastExit(t *testing.T) {
	e := openConfiguredBridge(t, filepath.Join(t.TempDir(), "state.sqlite"), true, func(config *browser.BridgeConfig) { config.MaxRealms = 1 })
	plan := e.start("view")
	testcheck.NoError(t, e.bridge.SealRealm(e.ctx, e.credentials.Token))
	openNext := func() error {
		_, err := e.bridge.OpenRealm(e.ctx, "next", "1123456789abcdef0123456789abcdef")
		return err
	}
	testcheck.ErrorIs(t, openNext(), frame.ErrCapacity, "a Realm that still runs an execution gave up its place")
	testcheck.NoError(t, e.bridge.Prove(e.ctx, e.credentials.Token, executionExit(plan)))
	testcheck.NoError(t, openNext())
}

func TestRetiringOwnerIsRefusedTheUseItWaitsFor(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "state.sqlite"), true)
	owner := e.start("owner")
	installed, err := e.host.Install(e.ctx, framehost.InstallationConfig{ID: "provider", Plugin: e.plugin, Enabled: true})
	testcheck.NoError(t, err)
	root := installed.Unit("view").Export("preview", e.first.Ref())
	binding, err := e.host.Plan(e.ctx, framehost.PlanRequest{Realm: e.credentials.Realm, Roots: []frame.ExportRef{root}})
	testcheck.NoError(t, err)
	command := e.command()
	wait, acquiring := e.startActivation(func() error {
		_, err := e.bridge.AcquirePlan(e.ctx, e.credentials.Token, command, binding, executionExit(owner))
		return err
	})
	provider, err := e.waitForPlan(wait, "provider")
	testcheck.NoError(t, err)
	testcheck.NoError(t, e.host.RetireInstance(e.ctx, owner.ExecutionID))
	testcheck.Equal(t, e.waitForFences(1)[0], executionExit(owner), "retired scope")
	e.admit(provider)
	testcheck.NoError(t, e.bridge.Ready(e.ctx, e.credentials.Token, e.readyReport(provider)))
	testcheck.ErrorIs(t, testcheck.Await(e.ctx, t, acquiring, "acquisition of a retiring owner"), framehost.ErrStaleBinding, "acquisition of a retiring owner")
	testcheck.NoError(t, e.bridge.Prove(e.ctx, e.credentials.Token, executionExit(owner)))
	testcheck.Equal(t, len(e.unreleased()), 0, "approvals of a refused acquisition")
}

func TestApplicationUseRetainsItsRetiringProviderUntilExecutionProof(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "state.sqlite"), true)
	plan := e.start("provider")
	_, acquired := e.acquire(plan)
	testcheck.NoError(t, e.host.RetireInstance(e.ctx, plan.ExecutionID))
	retained, err := e.store.Use(e.ctx, acquired.ID)
	if err != nil || retained.Released() {
		t.Fatalf("provider retirement substituted for the application's exit: %+v %v", retained, err)
	}
	if err := e.bridge.Prove(e.ctx, e.credentials.Token, executionExit(plan)); err != nil {
		t.Fatalf("original execution proof did not close its application Uses: %v", err)
	}
	retained, err = e.store.Use(e.ctx, acquired.ID)
	if err != nil || !retained.Released() {
		t.Fatalf("proven execution retained its application Use: %+v %v", retained, err)
	}
}

type foreignSource struct{ called bool }

func (s *foreignSource) Module(context.Context, framehost.UnitBinding) (browser.Artifact, error) {
	s.called = true
	return browser.Artifact{}, frame.ErrInvalid
}

func TestPrepareRefusesForeignHostBeforeSource(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "original.sqlite"), true)
	source := new(foreignSource)
	b, err := browser.NewBridge(t.Context(), browser.BridgeConfig{Host: e.host, Source: source})
	testcheck.NoError(t, err)
	cred, err := b.OpenRealm(e.ctx, "original", "0123456789abcdef0123456789abcdef")
	testcheck.NoError(t, err)
	gate := framehost.NewAdmission()
	db, err := sqlite.Open(e.ctx, sqlite.Config{Path: filepath.Join(t.TempDir(), "foreign.sqlite"), Admission: gate})
	testcheck.NoError(t, err)
	defer db.Close()
	h, err := framehost.New(e.ctx, framehost.Config{Authority: db})
	testcheck.NoError(t, err)
	defer h.Close(e.ctx)
	testcheck.NoError(t, h.Register(e.first, e.second))
	testcheck.NoError(t, h.RegisterDriver(b))
	_, err = h.Install(e.ctx, framehost.InstallationConfig{ID: "foreign", Plugin: e.plugin, Enabled: true})
	testcheck.NoError(t, err)
	_, err = activate(e.ctx, h, framehost.PlanRequest{Realm: cred.Realm, UnitRoots: []frame.UnitRef{{InstallationID: "foreign", Release: e.plugin.Revision(), UnitID: "view"}}})
	if !errors.Is(err, framehost.ErrFenced) || source.called {
		t.Fatalf("foreign setup reached source=%v: %v", source.called, err)
	}
}

func TestPlannedUseIsRefusedBeforeItStartsAProvider(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "state.sqlite"), true)
	owner := e.start("owner")
	_, err := e.host.Install(e.ctx, framehost.InstallationConfig{ID: "component", Plugin: e.plugin, Enabled: true})
	testcheck.NoError(t, err)
	root := frame.ExportRef{InstallationID: "component", Release: e.plugin.Revision(), UnitID: "view", Export: "preview", Contract: e.first.Ref()}
	for _, test := range []struct {
		name  string
		realm framehost.RealmID
		owner browser.ExitScope
		want  error
	}{
		{"missing-execution", e.credentials.Realm, browser.ExitScope{ExecutionID: "missing"}, framehost.ErrStaleBinding},
		{"missing-use", e.credentials.Realm, browser.ExitScope{ExecutionID: owner.ExecutionID, UseID: "missing"}, framehost.ErrStaleBinding},
		{"foreign-root", "another-realm", browser.ExitScope{}, frame.ErrInvalid},
		{"foreign-plan", "another-realm", executionExit(owner), frame.ErrInvalid},
	} {
		plan, err := e.host.Plan(e.ctx, framehost.PlanRequest{Realm: test.realm, Roots: []frame.ExportRef{root}})
		testcheck.NoError(t, err)
		_, err = e.bridge.AcquirePlan(e.ctx, e.credentials.Token, e.command(), plan, test.owner)
		testcheck.ErrorIs(t, err, test.want, test.name)
	}
	attempts, err := e.store.Attempts(e.ctx)
	if err != nil || len(attempts) != 1 {
		t.Fatalf("refused acquisition started a provider: %+v, %v", attempts, err)
	}
}

func TestUnadmittedRetirementRetriesOriginalProof(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.sqlite")
	e := openBridge(t, path, true)
	plan, done := e.pendingUnit("component")
	id := plan.ExecutionID
	db, err := sql.Open("sqlite", path+"?_pragma=busy_timeout(5000)")
	testcheck.NoError(t, err)
	defer db.Close()
	_, err = db.Exec("CREATE TRIGGER refuse_exit BEFORE UPDATE OF proof ON frame_attempts BEGIN SELECT RAISE(ABORT,'injected'); END")
	testcheck.NoError(t, err)
	testcheck.NoError(t, e.host.RetireInstance(e.ctx, id))
	if err = <-done; err == nil {
		t.Fatal("cancelled setup succeeded")
	}
	testcheck.Error(t, e.bridge.SealRealm(e.ctx, e.credentials.Token), "failed durable release acknowledged")
	poll, err := e.bridge.Poll(e.ctx, e.credentials.Token, browser.PollRequest{})
	if err != nil || len(poll.Plans) != 0 || len(poll.Fences) != 0 {
		t.Fatalf("unadmitted execution still concerns a Runtime: %+v, %v", poll, err)
	}
	_, err = db.Exec("DROP TRIGGER refuse_exit")
	testcheck.NoError(t, err)
	testcheck.NoError(t, e.bridge.SealRealm(e.ctx, e.credentials.Token))
	record, err := e.store.Attempt(e.ctx, id)
	if err != nil || !record.ExitProven() || record.Proof.Kind != "not-admitted" {
		t.Fatalf("release: %+v, %v", record, err)
	}
	testcheck.NoError(t, e.host.WaitInstanceRetired(e.ctx, id))
}

func TestBrowserOwnsCleanupBeforeRecordingCreation(t *testing.T) {
	e := openConfiguredBridge(t, filepath.Join(t.TempDir(), "state.sqlite"), true, func(c *browser.BridgeConfig) {
		c.PublicConfiguration = func(_ context.Context, s framehost.Setup) ([]byte, error) {
			for {
				_, err := s.Cleanup("test resource", func() error { return nil })
				if errors.Is(err, frame.ErrCapacity) {
					return nil, nil
				}
				if err != nil {
					return nil, err
				}
			}
		}
	})
	cred, err := e.bridge.OpenRealm(e.ctx, "full", "0123456789abcdef0123456789abcdef")
	testcheck.NoError(t, err)
	_, err = e.host.Install(e.ctx, framehost.InstallationConfig{ID: "component", Plugin: e.plugin, Enabled: true})
	testcheck.NoError(t, err)
	_, err = activate(e.ctx, e.host, framehost.PlanRequest{Realm: cred.Realm, UnitRoots: []frame.UnitRef{{InstallationID: "component", Release: e.plugin.Revision(), UnitID: "view"}}})
	testcheck.ErrorIs(t, err, frame.ErrCapacity, "full lifetime")
	records, err := e.store.Attempts(e.ctx)
	if err != nil || len(records) != 0 {
		t.Fatalf("creation approved without reserved cleanup: %v, %v", records, err)
	}
	testcheck.NoError(t, e.host.WaitRetired(e.ctx, "component"))
}

func TestNativeAndBrowserShareContractWithRealmLocalValues(t *testing.T) {
	for _, order := range []struct {
		name            string
		descriptorFirst bool
	}{{"typed first", false}, {"descriptor first", true}} {
		t.Run(order.name, func(t *testing.T) {
			e := openBridge(t, filepath.Join(t.TempDir(), "state.sqlite"), true)
			point, err := frame.NewPoint[testMetadata, string]("test.shared-realm-contract", "1")
			testcheck.NoError(t, err)
			descriptor, err := frame.ParseDeclaration(point.Ref(), point.Descriptor())
			testcheck.NoError(t, err)
			registerDescriptor := func() {
				t.Helper()
				testcheck.NoError(t, e.host.Register(descriptor))
			}
			if order.descriptorFirst {
				registerDescriptor()
			}
			testcheck.NoError(t, e.host.Register(point))
			if !order.descriptorFirst {
				registerDescriptor()
			}
			native, err := frame.Define(frame.Definition{Revision: framevalue.Hash([]byte("native-shared-contract")), Units: []frame.Unit{{
				Declaration: frame.UnitDeclaration{ID: "view", Profile: frame.NativeGo, Exports: []frame.ExportDeclaration{{Name: "shared", Contract: point.Ref()}}},
				Setup: func(context.Context, frame.Setup) ([]frame.ExportValue, error) {
					return []frame.ExportValue{frame.Offer("shared", point).Value(testMetadata{Label: "native"}, "native value")}, nil
				},
			}}})
			testcheck.NoError(t, err)
			_, err = e.host.Install(e.ctx, framehost.InstallationConfig{ID: "native", Plugin: native, Enabled: true})
			testcheck.NoError(t, err)
			nativeSource := frame.ExportRef{InstallationID: "native", Release: native.Revision(), UnitID: "view", Export: "shared", Contract: point.Ref()}
			plan, err := e.host.Plan(e.ctx, framehost.PlanRequest{Roots: []frame.ExportRef{nativeSource}})
			testcheck.NoError(t, err)
			scope, err := e.host.Admission().OpenScope(e.ctx, "native-contract-use")
			testcheck.NoError(t, err)
			use, err := e.host.Acquire(e.ctx, plan, framehost.UseConfig{Owner: frame.NewLifetime(e.ctx), Scope: scope})
			testcheck.NoError(t, err)
			testcheck.NoError(t, framehost.BorrowExport(e.ctx, use, nativeSource, func(_ context.Context, actual string) error {
				if actual != "native value" {
					t.Errorf("native value was replaced: %q", actual)
				}
				return nil
			}))
			_, err = use.Close(e.ctx)
			testcheck.NoError(t, err)
			e.plugin, err = frame.Define(frame.Definition{Revision: framevalue.Hash([]byte("browser-shared-contract")), Units: []frame.Unit{{Declaration: frame.UnitDeclaration{
				ID: "view", Profile: frame.BrowserJS,
				Exports: []frame.ExportDeclaration{{Name: "preview", Contract: e.first.Ref()}, {Name: "theme", Contract: e.second.Ref()}, {Name: "shared", Contract: point.Ref()}},
			}}}})
			testcheck.NoError(t, err)
			browserPlan := e.start("browser")
			additional := e.dynamicMember(browserPlan)
			additional.Export.Contract = point.Ref()
			testcheck.ErrorIs(t, e.bridge.Publish(e.ctx, e.credentials.Token, additional), nil, "browser-local dynamic value was refused")
		})
	}
}

func TestBrowserMetadataSurvivesGoTypeRegistrationAfterPublication(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "state.sqlite"), true)
	point, err := frame.NewPoint[testMetadata, string]("test.late-go-projection", "1")
	testcheck.NoError(t, err)
	descriptor, err := frame.ParseDeclaration(point.Ref(), point.Descriptor())
	testcheck.NoError(t, err)
	testcheck.NoError(t, e.host.Register(descriptor))
	e.plugin, err = frame.Define(frame.Definition{Revision: framevalue.Hash([]byte("browser-late-projection")), Units: []frame.Unit{{Declaration: frame.UnitDeclaration{
		ID: "view", Profile: frame.BrowserJS,
		Exports: []frame.ExportDeclaration{{Name: "preview", Contract: e.first.Ref()}, {Name: "theme", Contract: e.second.Ref()}, {Name: "shared", Contract: point.Ref()}},
	}}}})
	testcheck.NoError(t, err)
	plan := e.start("browser")
	publish := func(name string) {
		t.Helper()
		testcheck.NoError(t, e.bridge.Publish(e.ctx, e.credentials.Token, browser.PublicationRequest{
			Command: e.command(), ExecutionID: plan.ExecutionID, Export: frame.ExportDeclaration{Name: name, Contract: point.Ref()},
			ObjectID: name + "-object", MetadataJSON: `{"label":"` + name + `"}`,
		}))
	}
	publish("before")
	original, err := e.host.Snapshot(e.ctx, e.credentials.Realm, point.Ref())
	testcheck.NoError(t, err)
	testcheck.NoError(t, e.host.Register(point))
	assertMetadata := func(snapshot framehost.Snapshot, labels map[string]string) {
		t.Helper()
		candidates, err := framehost.Candidates(snapshot, point)
		if err != nil || len(candidates) != len(labels) {
			t.Fatalf("typed projection cannot read the original publication: %+v %v", candidates, err)
		}
		for _, candidate := range candidates {
			label, present := labels[candidate.Source().Export]
			if !present || candidate.Metadata.Label != label {
				t.Fatalf("metadata changed with Go registration: %+v", candidate.Metadata)
			}
		}
	}
	assertMetadata(original, map[string]string{"shared": "browser", "before": "before"})
	publish("after")
	current, err := e.host.Snapshot(e.ctx, e.credentials.Realm, point.Ref())
	testcheck.NoError(t, err)
	assertMetadata(current, map[string]string{"shared": "browser", "before": "before", "after": "after"})
	assertMetadata(original, map[string]string{"shared": "browser", "before": "before"})
}

func TestBrowserPublicationRejectsInvalidObjectRepresentations(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "state.sqlite"), true)
	plan := e.start("objects")
	prepare := func(value any) error {
		_, err := e.host.PreparePublication(e.ctx, plan.ExecutionID, frame.ExportValue{
			Name: "dynamic", Contract: e.first.Ref(), Metadata: testMetadata{Label: "dynamic"}, Value: value,
		})
		return err
	}
	for name, value := range map[string]any{
		"native value":            "not a browser object",
		"nil object":              (*browser.Object)(nil),
		"mutable object pointer":  &browser.Object{ID: "dynamic-object"},
		"invalid object identity": browser.Object{ID: "invalid object id"},
	} {
		testcheck.ErrorIs(t, prepare(value), frame.ErrContractMismatch, name)
	}
	testcheck.ErrorIs(t, prepare(browser.Object{ID: "dynamic-object"}), nil, "exact browser representation was refused")
}

func TestRouteNamesTheUseThatCarriesAnEventBetweenItsMembers(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "route.db"), true)
	event, err := frame.NewEvent[string]("test.ping", "1")
	testcheck.NoError(t, err)
	testcheck.NoError(t, e.host.Register(event))
	e.plugin, err = frame.Define(frame.Definition{Revision: framevalue.Hash([]byte("test-browser-emitter")), Units: []frame.Unit{{Declaration: frame.UnitDeclaration{
		ID: "view", Profile: frame.BrowserJS, Exports: []frame.ExportDeclaration{{Name: "preview", Contract: e.first.Ref()}, {Name: "ping", Contract: event.Ref()}},
	}}}})
	testcheck.NoError(t, err)
	local := e.start("emitter")
	ping, preview := local.Unit.Source.Export("ping", event.Ref()), local.Unit.Source.Export("preview", e.first.Ref())
	plan, err := e.host.Plan(e.ctx, framehost.PlanRequest{Realm: e.credentials.Realm, Roots: []frame.ExportRef{ping}})
	testcheck.NoError(t, err)
	acquired, err := e.bridge.AcquirePlan(e.ctx, e.credentials.Token, e.command(), plan, browser.ExitScope{})
	testcheck.NoError(t, err)
	route := func(source, receiver frame.ExportRef) (browser.RouteGrant, error) {
		return e.bridge.Route(e.ctx, e.credentials.Token, acquired.Scope(), source, receiver)
	}
	grant, err := route(ping, ping)
	testcheck.NoError(t, err)
	if grant.Contract != event.Ref() || grant.Use != acquired.Scope() {
		t.Fatalf("route named another event or Use: %+v", grant)
	}
	for name, receiver := range map[string]frame.ExportRef{"undeclared member": local.Unit.Source.Export("other", event.Ref()), "Point member": preview} {
		_, err := route(ping, receiver)
		testcheck.ErrorIs(t, err, frame.ErrContractMismatch, name)
	}
	_, err = e.bridge.Route(e.ctx, e.credentials.Token, executionExit(local), ping, ping)
	testcheck.ErrorIs(t, err, framehost.ErrStaleBinding, "an execution carried an event without a Use")
	testcheck.NoError(t, e.bridge.Prove(e.ctx, e.credentials.Token, acquired.Scope()))
	_, err = route(ping, ping)
	testcheck.ErrorIs(t, err, framehost.ErrStaleBinding, "route survived its original Use")
}
