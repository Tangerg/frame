package browser_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go"
	"github.com/Tangerg/frame/sdk/go/browser"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	"github.com/Tangerg/frame/sdk/go/sqlite"
	"github.com/Tangerg/frame/sdk/go/value"
)

func TestReturnedGrantCannotChangeAdmission(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "state.sqlite"), true)
	p := e.start("component")
	req, grant := e.acquire(p, "original")
	grant.Objects[0].ObjectID = "changed"
	testcheck.ErrorIs(t, e.bridge.ValidateUse(e.ctx, e.credentials.Token, grant), framehost.ErrStaleBinding, "changed grant")
	replay, err := e.bridge.Acquire(e.ctx, e.credentials.Token, req)
	testcheck.NoError(t, err)
	testcheck.NoError(t, e.bridge.ValidateUse(e.ctx, e.credentials.Token, replay))
	testcheck.NoError(t, e.host.RetireInstance(e.ctx, p.Execution.ID))
	if result, err := e.bridge.AdmitPlan(e.ctx, e.credentials.Token, p); err != nil || result.Decision != browser.PlanCleanupRequired {
		t.Fatalf("retiring instance lost its original cleanup obligation: %+v %v", result, err)
	}
}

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
	root := framehost.ExportRef{InstallationID: "refused", Release: e.plugin.Revision(), UnitID: "view", Export: "preview", Contract: e.first.Ref()}
	_, err = e.host.ActivateIn(e.ctx, credentials.Realm.HostRealm(), root)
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
	if _, err = b.Snapshot(e.ctx, first.Token, snapshotRequest(e.first.Ref().Name)); !errors.Is(err, framehost.ErrFenced) {
		t.Fatal(err)
	}
	_, err = b.Poll(e.ctx, first.Token, browser.PollRequest{})
	testcheck.NoError(t, err)
}

func TestRealmApplicationOutlivesItsOpeningRequest(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "state.sqlite"), true)
	opening, cancel := context.WithCancel(e.ctx)
	credentials, err := e.bridge.OpenRealm(opening, "open-application", "0123456789abcdef0123456789abcdef")
	testcheck.NoError(t, err)
	cancel()
	e.credentials = credentials
	plan := e.start("application")
	_, grant := e.acquire(plan, "application-use")
	testcheck.ErrorIs(t, e.bridge.ValidateUse(e.ctx, credentials.Token, grant), nil, "request cancellation closed the Realm application")
}

func TestApplicationUseRetainsItsRetiringProviderUntilExecutionProof(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "state.sqlite"), true)
	plan := e.start("provider")
	_, grant := e.acquire(plan, "application-use")
	testcheck.NoError(t, e.host.RetireInstance(e.ctx, plan.Execution.ID))
	retained, err := e.store.Use(e.ctx, grant.ID)
	if err != nil || retained.Released() {
		t.Fatalf("provider retirement substituted for the application's exit: %+v %v", retained, err)
	}
	if ack, err := e.bridge.Prove(e.ctx, e.credentials.Token, executionProof(plan)); err != nil || !ack.Recorded {
		t.Fatalf("original execution proof did not close its application Uses: %+v %v", ack, err)
	}
	retained, err = e.store.Use(e.ctx, grant.ID)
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
	_, err = h.ActivateUnit(e.ctx, cred.Realm.HostRealm(), framehost.UnitRef{InstallationID: "foreign", Release: e.plugin.Revision(), UnitID: "view"})
	if !errors.Is(err, framehost.ErrFenced) || source.called {
		t.Fatalf("foreign setup reached source=%v: %v", source.called, err)
	}
}

func TestAcquisitionRefusalDoesNotConsumePendingBudget(t *testing.T) {
	e, b := snapshotBridge(t)
	r, err := b.OpenRealm(e.ctx, "one", "0123456789abcdef0123456789abcdef")
	testcheck.NoError(t, err)
	_, err = e.host.Install(e.ctx, framehost.InstallationConfig{ID: "component", Plugin: e.plugin, Enabled: true})
	testcheck.NoError(t, err)
	root := framehost.ExportRef{InstallationID: "component", Release: e.plugin.Revision(), UnitID: "view", Export: "preview", Contract: e.first.Ref()}
	plan, err := e.host.PlanWith(e.ctx, r.Realm.HostRealm(), nil, root)
	testcheck.NoError(t, err)
	for _, op := range []string{"first", "second", "third", "first"} {
		_, err = b.AcquirePlan(e.ctx, r.Token, op, plan, "missing")
		if !errors.Is(err, framehost.ErrStaleBinding) {
			t.Fatalf("%s: %v", op, err)
		}
	}
}

func TestUnadmittedRetirementRetriesOriginalProof(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.sqlite")
	e := openBridge(t, path, true)
	cred, err := e.bridge.OpenRealm(e.ctx, "op", "0123456789abcdef0123456789abcdef")
	testcheck.NoError(t, err)
	_, err = e.host.Install(e.ctx, framehost.InstallationConfig{ID: "component", Plugin: e.plugin, Enabled: true})
	testcheck.NoError(t, err)
	done := make(chan error, 1)
	go func() {
		_, err := e.host.ActivateUnit(e.ctx, cred.Realm.HostRealm(), framehost.UnitRef{InstallationID: "component", Release: e.plugin.Revision(), UnitID: "view"})
		done <- err
	}()
	var id string
	for id == "" {
		records, err := e.store.Attempts(e.ctx)
		testcheck.NoError(t, err)
		if len(records) > 0 {
			id = records[0].Attempt.ID
			break
		}
		testcheck.Await(t, e.ctx, time.After(time.Millisecond), "time.After(time.Millisecond)")
	}
	db, err := sql.Open("sqlite", path+"?_pragma=busy_timeout(5000)")
	testcheck.NoError(t, err)
	defer db.Close()
	_, err = db.Exec("CREATE TRIGGER refuse_exit BEFORE UPDATE OF proof ON frame_attempts BEGIN SELECT RAISE(ABORT,'injected'); END")
	testcheck.NoError(t, err)
	testcheck.NoError(t, e.host.RetireInstance(e.ctx, id))
	if err = <-done; err == nil {
		t.Fatal("cancelled setup succeeded")
	}
	poll, err := e.bridge.Poll(e.ctx, cred.Token, browser.PollRequest{})
	if err != nil || len(poll.Plans) != 0 {
		t.Fatalf("retired plan exposed: %+v, %v", poll, err)
	}
	if err = e.bridge.SealRealm(e.ctx, cred.Token); err == nil {
		t.Fatal("failed durable release acknowledged")
	}
	_, err = db.Exec("DROP TRIGGER refuse_exit")
	testcheck.NoError(t, err)
	testcheck.NoError(t, e.bridge.SealRealm(e.ctx, cred.Token))
	record, err := e.store.Attempt(e.ctx, id)
	if err != nil || !record.ExitProven() || record.Proof.Kind != "not-admitted" {
		t.Fatalf("release: %+v, %v", record, err)
	}
	testcheck.NoError(t, e.host.WaitInstanceRetired(e.ctx, id))
}

type blockingModules struct{ entered, resume chan struct{} }

func (s blockingModules) Module(ctx context.Context, _ framehost.UnitBinding) (browser.Artifact, error) {
	select {
	case s.entered <- struct{}{}:
	case <-ctx.Done():
		return browser.Artifact{}, context.Cause(ctx)
	}
	select {
	case <-s.resume:
		return browser.Artifact{}, framehost.ErrUnavailable
	case <-ctx.Done():
		return browser.Artifact{}, context.Cause(ctx)
	}
}

func TestPrepareReservesCapacityBeforeResolvingAModule(t *testing.T) {
	source := blockingModules{make(chan struct{}, 2), make(chan struct{})}
	e := openConfiguredBridge(t, filepath.Join(t.TempDir(), "state.sqlite"), true, func(c *browser.BridgeConfig) { c.Source = source; c.MaxPending = 1 })
	cred, err := e.bridge.OpenRealm(e.ctx, "original", "0123456789abcdef0123456789abcdef")
	testcheck.NoError(t, err)
	other, err := e.bridge.OpenRealm(e.ctx, "other", "fedcba9876543210fedcba9876543210")
	testcheck.NoError(t, err)
	for _, id := range []framehost.InstallationID{"first", "second"} {
		_, err = e.host.Install(e.ctx, framehost.InstallationConfig{ID: id, Plugin: e.plugin, Enabled: true})
		testcheck.NoError(t, err)
	}
	activate := func(credential browser.Credentials, id framehost.InstallationID) error {
		_, err := e.host.ActivateUnit(e.ctx, credential.Realm.HostRealm(), framehost.UnitRef{InstallationID: id, Release: e.plugin.Revision(), UnitID: "view"})
		return err
	}
	done := make(chan error, 1)
	go func() { done <- activate(cred, "first") }()
	testcheck.Await(t, e.ctx, source.entered, "source.entered")
	second := make(chan error, 1)
	go func() { second <- activate(other, "second") }()
	select {
	case <-source.entered:
		close(source.resume)
		t.Fatal("second creation passed the only pending slot")
	case err := <-second:
		if !errors.Is(err, frame.ErrCapacity) {
			close(source.resume)
			t.Fatal(err)
		}
	case <-e.ctx.Done():
		close(source.resume)
		t.Fatal(e.ctx.Err())
	}
	close(source.resume)
	if err = <-done; !errors.Is(err, framehost.ErrUnavailable) {
		t.Fatal(err)
	}
}

func TestRetiredExecutionCannotProveAnotherPublication(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "state.sqlite"), true)
	old := e.start("retired")
	live := e.start("live")
	_, err := e.bridge.Prove(e.ctx, e.credentials.Token, executionProof(old))
	testcheck.NoError(t, err)
	request := browser.PublicationRequest{OperationID: "publish", Authority: live.Authority, Realm: live.Realm, Execution: live.Execution, Object: browser.ObjectRef{ObjectID: "new-object", Export: browser.LocalExport{InstanceID: live.Execution.ID, Name: "dynamic", Contract: e.first.Ref()}}, MetadataJSON: `{"label":"dynamic"}`}
	published, err := e.bridge.Publish(e.ctx, e.credentials.Token, request)
	if err != nil || published.Decision != browser.Accepted {
		t.Fatalf("publish: %+v, %v", published, err)
	}
	foreign := executionProof(old)
	foreign.ScopeKind = browser.PublicationScope
	foreign.PublicationOperationID = published.Publication.OperationID
	foreign.CloseID = "forged-close"
	if _, err = e.bridge.Prove(e.ctx, e.credentials.Token, foreign); !errors.Is(err, framehost.ErrStaleBinding) {
		t.Fatalf("foreign publication proof: %v", err)
	}
	withdrawn, err := e.bridge.Withdraw(e.ctx, e.credentials.Token, browser.Withdrawal{Authority: live.Authority, OperationID: published.Publication.OperationID})
	if err != nil || withdrawn.Decision != browser.Accepted {
		t.Fatalf("original publication lost: %+v, %v", withdrawn, err)
	}
	proof := executionProof(live)
	proof.ScopeKind = browser.PublicationScope
	proof.PublicationOperationID = published.Publication.OperationID
	proof.CloseID = "real-close"
	_, err = e.bridge.Prove(e.ctx, e.credentials.Token, proof)
	testcheck.NoError(t, err)
}

func TestUnicodeAcquisitionReceiptDoesNotConsumeCapacity(t *testing.T) {
	e := openConfiguredBridge(t, filepath.Join(t.TempDir(), "state.sqlite"), true, func(c *browser.BridgeConfig) { c.MaxPending = 1 })
	plan := e.start("test")
	root := framehost.ExportRef{InstallationID: "test", Release: e.plugin.Revision(), UnitID: "view", Export: "preview", Contract: e.first.Ref()}
	binding, err := e.host.PlanWith(e.ctx, e.credentials.Realm.HostRealm(), nil, root)
	testcheck.NoError(t, err)
	var original browser.UseGrant
	for _, id := range []string{"操作一", "操作二", "操作一"} {
		grant, err := e.bridge.AcquirePlan(e.ctx, e.credentials.Token, id, binding, "")
		testcheck.NoError(t, err)
		if original.ID == "" {
			original = grant
		}
		if id == "操作一" && grant.ID != original.ID {
			t.Fatal("Unicode replay minted another grant")
		}
		_, err = e.bridge.Prove(e.ctx, e.credentials.Token, useProof(plan, grant))
		testcheck.NoError(t, err)
	}
}

type databaseWait struct {
	context.Context
	once    sync.Once
	waiting chan struct{}
}

func (c *databaseWait) Done() <-chan struct{} {
	c.once.Do(func() { close(c.waiting) })
	return c.Context.Done()
}

func TestReceiptLookupsShareAndRespectPendingCapacity(t *testing.T) {
	e := openConfiguredBridge(t, filepath.Join(t.TempDir(), "state.sqlite"), true, func(c *browser.BridgeConfig) { c.MaxPending = 1 })
	cred, err := e.bridge.OpenRealm(e.ctx, "readers", "0123456789abcdef0123456789abcdef")
	testcheck.NoError(t, err)
	locked, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	readDone := make(chan error, 1)
	go func() {
		readDone <- e.store.Read(e.ctx, func(sqlite.Reader) error { close(locked); <-release; return nil })
	}()
	<-locked
	start := func(id string) (<-chan error, <-chan struct{}) {
		ctx := &databaseWait{Context: e.ctx, waiting: make(chan struct{})}
		result := make(chan error, 1)
		go func() { _, err := e.bridge.Publication(ctx, cred.Token, id); result <- err }()
		return result, ctx.waiting
	}
	first, waiting := start("original")
	testcheck.Await(t, e.ctx, waiting, "waiting")
	second, waiting := start("original")
	testcheck.Await(t, e.ctx, waiting, "waiting")
	if _, err = e.bridge.Publication(e.ctx, cred.Token, "different"); !errors.Is(err, frame.ErrCapacity) {
		t.Fatalf("other lookup: %v", err)
	}
	unblock()
	for _, done := range []<-chan error{readDone, first, second} {
		testcheck.NoError(t, <-done)
	}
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
	_, err = e.host.ActivateUnit(e.ctx, cred.Realm.HostRealm(), framehost.UnitRef{InstallationID: "component", Release: e.plugin.Revision(), UnitID: "view"})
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
			point, err := framehost.NewPoint[testMetadata, string]("test.shared-realm-contract", "1")
			testcheck.NoError(t, err)
			descriptor, err := framehost.ParseDeclaration(point.Ref(), point.Descriptor())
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
			native, err := framehost.Define(framehost.Definition{Revision: value.Hash([]byte("native-shared-contract")), Units: []framehost.Unit{{
				Declaration: framehost.UnitDeclaration{ID: "view", Profile: framehost.NativeGo, Exports: []framehost.ExportDeclaration{{Name: "shared", Contract: point.Ref()}}},
				Setup: func(context.Context, framehost.Setup) ([]framehost.ExportValue, error) {
					return []framehost.ExportValue{framehost.Offer("shared", point).Value(testMetadata{Label: "native"}, "native value")}, nil
				},
			}}})
			testcheck.NoError(t, err)
			_, err = e.host.Install(e.ctx, framehost.InstallationConfig{ID: "native", Plugin: native, Enabled: true})
			testcheck.NoError(t, err)
			nativeSource := framehost.ExportRef{InstallationID: "native", Release: native.Revision(), UnitID: "view", Export: "shared", Contract: point.Ref()}
			plan, err := e.host.Plan(e.ctx, nativeSource)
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
			e.plugin, err = framehost.Define(framehost.Definition{Revision: value.Hash([]byte("browser-shared-contract")), Units: []framehost.Unit{{Declaration: framehost.UnitDeclaration{
				ID: "view", Profile: framehost.BrowserJS,
				Exports: []framehost.ExportDeclaration{{Name: "preview", Contract: e.first.Ref()}, {Name: "theme", Contract: e.second.Ref()}, {Name: "shared", Contract: point.Ref()}},
			}}}})
			testcheck.NoError(t, err)
			browserPlan := e.start("browser")
			reference := browser.ObjectRef{Export: browser.LocalExport{InstanceID: browserPlan.Execution.ID, Name: "additional", Contract: point.Ref()}, ObjectID: "additional-object"}
			published, err := e.bridge.Publish(e.ctx, e.credentials.Token, browser.PublicationRequest{
				OperationID: "additional-publication", Authority: browserPlan.Authority, Realm: browserPlan.Realm, Execution: browserPlan.Execution,
				Object: reference, MetadataJSON: `{"label":"browser"}`,
			})
			if err != nil || published.Decision != browser.Accepted {
				t.Fatalf("browser-local dynamic value was refused: %+v %v", published, err)
			}
		})
	}
}

func TestBrowserMetadataSurvivesGoTypeRegistrationAfterPublication(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "state.sqlite"), true)
	point, err := framehost.NewPoint[testMetadata, string]("test.late-go-projection", "1")
	testcheck.NoError(t, err)
	descriptor, err := framehost.ParseDeclaration(point.Ref(), point.Descriptor())
	testcheck.NoError(t, err)
	testcheck.NoError(t, e.host.Register(descriptor))
	e.plugin, err = framehost.Define(framehost.Definition{Revision: value.Hash([]byte("browser-late-projection")), Units: []framehost.Unit{{Declaration: framehost.UnitDeclaration{
		ID: "view", Profile: framehost.BrowserJS,
		Exports: []framehost.ExportDeclaration{{Name: "preview", Contract: e.first.Ref()}, {Name: "theme", Contract: e.second.Ref()}, {Name: "shared", Contract: point.Ref()}},
	}}}})
	testcheck.NoError(t, err)
	plan := e.start("browser")
	publish := func(name string) {
		t.Helper()
		result, err := e.bridge.Publish(e.ctx, e.credentials.Token, browser.PublicationRequest{
			OperationID: name, Authority: plan.Authority, Realm: plan.Realm, Execution: plan.Execution,
			Object:       browser.ObjectRef{Export: browser.LocalExport{InstanceID: plan.Execution.ID, Name: name, Contract: point.Ref()}, ObjectID: name + "-object"},
			MetadataJSON: `{"label":"` + name + `"}`,
		})
		if err != nil || result.Decision != browser.Accepted {
			t.Fatalf("publish %s: %+v %v", name, result, err)
		}
	}
	publish("before")
	original, err := e.host.SnapshotIn(e.ctx, plan.Realm.HostRealm(), point.Ref())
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
	current, err := e.host.SnapshotIn(e.ctx, plan.Realm.HostRealm(), point.Ref())
	testcheck.NoError(t, err)
	assertMetadata(current, map[string]string{"shared": "browser", "before": "before", "after": "after"})
	assertMetadata(original, map[string]string{"shared": "browser", "before": "before"})
}

func TestBrowserPublicationRejectsInvalidObjectRepresentations(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "state.sqlite"), true)
	plan := e.start("objects")
	reference := browser.ObjectRef{Export: browser.LocalExport{InstanceID: plan.Execution.ID, Name: "dynamic", Contract: e.first.Ref()}, ObjectID: "dynamic-object"}
	otherInstance, otherName, otherContract, invalidID := reference, reference, reference, reference
	otherInstance.Export.InstanceID = "another-instance"
	otherName.Export.Name = "another-export"
	otherContract.Export.Contract = e.second.Ref()
	invalidID.ObjectID = "invalid object id"
	for _, test := range []struct {
		name  string
		value any
	}{
		{"native value", "not a browser object"},
		{"nil object", (*browser.Object)(nil)},
		{"mutable object pointer", &browser.Object{Reference: reference}},
		{"another instance", browser.Object{Reference: otherInstance}},
		{"another export", browser.Object{Reference: otherName}},
		{"another contract", browser.Object{Reference: otherContract}},
		{"invalid object identity", browser.Object{Reference: invalidID}},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, err := e.host.PreparePublication(e.ctx, plan.Execution.ID, framehost.ExportValue{
				Name: reference.Export.Name, Contract: e.first.Ref(), Metadata: testMetadata{Label: "dynamic"}, Value: test.value,
			})
			testcheck.ErrorIs(t, err, frame.ErrContractMismatch, "invalid browser representation was admitted")
		})
	}
	_, err := e.host.PreparePublication(e.ctx, plan.Execution.ID, framehost.ExportValue{
		Name: reference.Export.Name, Contract: e.first.Ref(), Metadata: testMetadata{Label: "dynamic"}, Value: browser.Object{Reference: reference},
	})
	testcheck.ErrorIs(t, err, nil, "exact browser representation was refused")
}

// routedUse acquires a Use whose single root is a native event export.
func routedUse(t *testing.T, e *bridgeEnvironment) (browser.UseGrant, browser.LocalExport) {
	t.Helper()
	event, err := framehost.NewEvent[string]("test.ping", "1")
	testcheck.NoError(t, err)
	testcheck.NoError(t, e.host.Register(event))
	plugin, err := framehost.Define(framehost.Definition{Revision: value.Hash([]byte("test-browser-emitter")), Units: []framehost.Unit{{Declaration: framehost.UnitDeclaration{ID: "emitter", Profile: framehost.BrowserJS, Exports: []framehost.ExportDeclaration{{Name: "ping", Contract: event.Ref()}}}}}})
	testcheck.NoError(t, err)
	credentials, err := e.bridge.OpenRealm(e.ctx, "open-route", "0123456789abcdef0123456789abcdef")
	testcheck.NoError(t, err)
	e.credentials = credentials
	_, err = e.host.Install(e.ctx, framehost.InstallationConfig{ID: "emitter", Plugin: plugin, Enabled: true})
	testcheck.NoError(t, err)
	root := framehost.ExportRef{InstallationID: "emitter", Release: plugin.Revision(), UnitID: "emitter", Export: "ping", Contract: event.Ref()}
	plan, err := e.host.PlanWith(e.ctx, credentials.Realm.HostRealm(), nil, root)
	testcheck.NoError(t, err)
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
		testcheck.Await(e.t, e.ctx, time.After(time.Millisecond), "time.After(time.Millisecond)")
	}
}

func TestRouteGrantsEventDeliveryWithinItsOriginalUse(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "route.db"), true)
	grant, export := routedUse(t, e)
	route, err := e.bridge.Route(e.ctx, e.credentials.Token, grant, export, export)
	testcheck.NoError(t, err)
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
	_, err = e.bridge.Route(e.ctx, e.credentials.Token, grant, export, undeclared)
	testcheck.ErrorIs(t, err, framehost.ErrStaleBinding, "route outside its grant")
	forged := route
	forged.ID = "unissued"
	_, err = e.bridge.ValidateRoute(e.ctx, e.credentials.Token, forged)
	testcheck.ErrorIs(t, err, framehost.ErrStaleBinding, "unissued route")
	original := route
	original.Use.Objects = slices.Clone(route.Use.Objects)
	route.Use.Objects[0].ObjectID = "changed"
	_, err = e.bridge.ValidateRoute(e.ctx, e.credentials.Token, route)
	testcheck.ErrorIs(t, err, framehost.ErrStaleBinding, "route admitted a different object")
	_, err = e.bridge.ValidateRoute(e.ctx, e.credentials.Token, original)
	testcheck.ErrorIs(t, err, nil, "caller mutation changed the issued route")
	_, err = e.bridge.Prove(e.ctx, e.credentials.Token, useProof(e.plans[0], grant))
	testcheck.NoError(t, err)
	_, err = e.bridge.ValidateRoute(e.ctx, e.credentials.Token, original)
	testcheck.ErrorIs(t, err, framehost.ErrStaleBinding, "route survived its original Use")
}
