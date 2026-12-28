package browser_test

import (
	"bytes"
	"context"
	jsonv1 "encoding/json"
	"errors"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/runtime/browser"
	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/runtime/sqlite"
	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

type testMetadata struct {
	Label string `json:"label"`
}

type testModules struct{}

func (testModules) Module(context.Context, framehost.UnitBinding) (browser.Artifact, error) {
	return browser.Artifact{Path: "/plugins/test.js", Digest: framevalue.Hash([]byte("test-module"))}, nil
}

func activate(ctx context.Context, host framehost.Host, request framehost.PlanRequest) (framehost.BindingPlan, error) {
	plan, err := host.Plan(ctx, request)
	if err != nil {
		return framehost.BindingPlan{}, err
	}
	return host.Activate(ctx, plan)
}

type bridgeEnvironment struct {
	t           *testing.T
	ctx         context.Context
	store       sqlite.Store
	host        framehost.Host
	log         *bytes.Buffer
	bridge      *browser.Bridge
	credentials browser.Credentials
	first       frame.Point[testMetadata, browser.Object]
	second      frame.Point[testMetadata, browser.Object]
	plans       []browser.LocalPlan
	plugin      *frame.Plugin
	slots       uint16
}

func openBridge(t *testing.T, path string, cleanup bool) *bridgeEnvironment {
	return openConfiguredBridge(t, path, cleanup, nil)
}

func openConfiguredBridge(t *testing.T, path string, cleanup bool, configure func(*browser.BridgeConfig)) *bridgeEnvironment {
	t.Helper()
	return openBridgeEnvironment(t, sqlite.Config{Path: path}, cleanup, configure)
}

func openBridgeEnvironment(t *testing.T, storeConfig sqlite.Config, cleanup bool, configure func(*browser.BridgeConfig)) *bridgeEnvironment {
	t.Helper()
	log := new(bytes.Buffer)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	admission := framehost.NewAdmission()
	storeConfig.Admission = admission
	store, err := sqlite.Open(ctx, storeConfig)
	testcheck.NoError(t, err)
	host, err := framehost.New(context.Background(), framehost.Config{Authority: store, Log: slog.New(slog.NewTextHandler(log, nil))})
	testcheck.NoError(t, err)
	first, err := frame.NewPoint[testMetadata, browser.Object]("test.preview", "1")
	testcheck.NoError(t, err)
	second, err := frame.NewPoint[testMetadata, browser.Object]("test.theme", "1")
	testcheck.NoError(t, err)
	testcheck.NoError(t, host.Register(first, second))
	config := browser.BridgeConfig{Host: host, Source: testModules{}, Points: []frame.ContractRef{first.Ref(), second.Ref()}}
	if configure != nil {
		configure(&config)
	}
	bridge, err := browser.NewBridge(t.Context(), config)
	testcheck.NoError(t, err)
	testcheck.NoError(t, host.RegisterDriver(bridge))
	plugin, err := frame.Define(frame.Definition{Revision: framevalue.Hash([]byte("test-browser-plugin")), Units: []frame.Unit{{Declaration: frame.UnitDeclaration{ID: "view", Profile: frame.BrowserJS, Exports: []frame.ExportDeclaration{{Name: "preview", Contract: first.Ref()}, {Name: "theme", Contract: second.Ref()}}}}}})
	testcheck.NoError(t, err)
	e := &bridgeEnvironment{t: t, ctx: ctx, store: store, host: host, log: log, bridge: bridge, first: first, second: second, plugin: plugin}
	if cleanup {
		t.Cleanup(func() {
			for _, plan := range e.plans {
				if err := bridge.Prove(e.ctx, e.credentials.Token, executionExit(plan)); err != nil {
					t.Errorf("execution proof: %v", err)
					continue
				}
				if err := host.WaitInstanceRetired(e.ctx, plan.ExecutionID); err != nil {
					t.Errorf("join proven instance: %v", err)
				}
			}
			closeCtx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			outcome, err := host.Close(closeCtx)
			if !outcome.Released {
				t.Errorf("Host did not release: %+v %v", outcome, err)
			}
			testcheck.Check(t, store.Close())
		})
	}
	return e
}

func (e *bridgeEnvironment) beginActivation(id string) (browser.LocalPlan, <-chan error) {
	e.t.Helper()
	if e.credentials.Token == "" {
		credentials, err := e.bridge.OpenRealm(e.ctx, "open-test", "0123456789abcdef0123456789abcdef")
		if err != nil {
			e.t.Fatal(err)
		}
		e.credentials = credentials
	}
	if _, err := e.host.Install(e.ctx, framehost.InstallationConfig{ID: frame.InstallationID(id), Plugin: e.plugin, Configuration: []byte(`{"privateCredential":"must-not-reach-js"}`), Enabled: true}); err != nil {
		e.t.Fatal(err)
	}
	return e.beginInstalledActivation(id)
}

func (e *bridgeEnvironment) beginInstalledActivation(id string) (browser.LocalPlan, <-chan error) {
	e.t.Helper()
	root := frame.ExportRef{InstallationID: frame.InstallationID(id), Release: e.plugin.Revision(), UnitID: "view", Export: "preview", Contract: e.first.Ref()}
	wait, done := e.startActivation(func() error {
		_, err := activate(e.ctx, e.host, framehost.PlanRequest{Realm: e.credentials.Realm, Roots: []frame.ExportRef{root}})
		return err
	})
	plan, err := e.waitForPlan(wait, root.InstallationID)
	testcheck.NoError(e.t, err)
	e.admit(plan)
	return plan, done
}

func (e *bridgeEnvironment) startActivation(run func() error) (context.Context, <-chan error) {
	wait, stop := context.WithCancelCause(e.ctx)
	done := make(chan error, 1)
	go func() {
		err := run()
		done <- err
		stop(err)
	}()
	return wait, done
}

func (e *bridgeEnvironment) waitForPlan(ctx context.Context, id frame.InstallationID) (browser.LocalPlan, error) {
	var request browser.PollRequest
	for {
		projection, err := e.bridge.Poll(ctx, e.credentials.Token, request)
		if err != nil {
			return browser.LocalPlan{}, err
		}
		for _, plan := range projection.Plans {
			if plan.Unit.Source.InstallationID == id {
				return plan, nil
			}
		}
		request.After = projection.Revision
	}
}

func (e *bridgeEnvironment) readyReport(plan browser.LocalPlan) browser.ReadyReport {
	e.t.Helper()
	id := string(plan.Unit.Source.InstallationID)
	objects := []browser.PreparedObject{}
	for _, declaration := range plan.Unit.Exports {
		prepared := browser.PreparedObject{Export: declaration.Name, ObjectID: id + ":" + declaration.Name}
		if declaration.Contract.Kind == frame.PointKind {
			prepared.MetadataJSON = `{"label":"` + id + `"}`
		}
		objects = append(objects, prepared)
	}
	return browser.ReadyReport{ExecutionID: plan.ExecutionID, Objects: objects}
}

func (e *bridgeEnvironment) start(id string) browser.LocalPlan {
	e.t.Helper()
	plan, done := e.beginActivation(id)
	testcheck.NoError(e.t, e.bridge.Ready(e.ctx, e.credentials.Token, e.readyReport(plan)))
	testcheck.NoError(e.t, <-done)
	return plan
}

func (e *bridgeEnvironment) admit(plan browser.LocalPlan) {
	e.t.Helper()
	testcheck.NoError(e.t, e.admitScope(executionExit(plan)))
	e.plans = append(e.plans, plan)
}

func (e *bridgeEnvironment) admitScope(scope browser.ExitScope) error {
	return e.bridge.Admit(e.ctx, e.credentials.Token, scope)
}

func (e *bridgeEnvironment) selectionRequest(plan browser.LocalPlan) browser.AcquireRequest {
	e.t.Helper()
	snapshot := e.snapshot(e.first.Ref(), e.second.Ref())
	request := browser.AcquireRequest{Command: e.command(), Owner: executionExit(plan), Reads: snapshot.Reads, Selections: []browser.Selection{}}
	for _, read := range snapshot.Reads {
		chosen := []string{}
		for _, candidate := range snapshot.Candidates {
			if candidate.Source.Contract == read.Point && candidate.Source.InstallationID == plan.Unit.Source.InstallationID {
				chosen = append(chosen, candidate.PublicationID)
			}
		}
		request.Selections = append(request.Selections, browser.Selection{Point: read.Point, Rule: "test/all/1", PublicationIDs: chosen})
	}
	return request
}

func (e *bridgeEnvironment) acquire(plan browser.LocalPlan) (browser.AcquireRequest, browser.AcquiredUse) {
	e.t.Helper()
	request := e.selectionRequest(plan)
	acquired, err := e.bridge.Acquire(e.ctx, e.credentials.Token, request)
	testcheck.NoError(e.t, err)
	testcheck.Equal(e.t, acquired.Owner, request.Owner, "acquired Use changed its owner")
	testcheck.NoError(e.t, e.admitScope(acquired.Scope()))
	return request, acquired
}

func (e *bridgeEnvironment) dynamicMember(plan browser.LocalPlan) browser.PublicationRequest {
	return browser.PublicationRequest{
		Command:     e.command(),
		ExecutionID: plan.ExecutionID, Export: frame.ExportDeclaration{Name: "dynamic", Contract: e.first.Ref()},
		ObjectID: "dynamic-object", MetadataJSON: `{"label":"dynamic"}`,
	}
}

func executionExit(plan browser.LocalPlan) browser.ExitScope {
	return browser.ExitScope{ExecutionID: plan.ExecutionID}
}

func TestBridgeExactPlanCaptureUseAndProof(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "store.db"), true)
	plan := e.start("first")
	testcheck.Equal(t, plan.Unit.ConfigurationJSON, "{}", "opaque installation configuration was sent to the Realm")
	wire, err := jsonv1.Marshal(plan)
	testcheck.NoError(t, err)
	privateDigest := framevalue.Hash([]byte(`{"privateCredential":"must-not-reach-js"}`))
	if bytes.Contains(wire, []byte("must-not-reach-js")) || bytes.Contains(wire, []byte(privateDigest.String())) {
		t.Fatal("plan exposed the private installation configuration or its digest")
	}
	request, acquired := e.acquire(plan)
	if !slices.Equal(acquired.Objects, []string{"first:preview", "first:theme"}) {
		t.Fatalf("multi-Point capture lost objects: %+v", acquired)
	}
	repeated, err := e.bridge.Acquire(e.ctx, e.credentials.Token, request)
	if err != nil || repeated.ID != acquired.ID {
		t.Fatalf("lost ACK created another Use: %+v %v", repeated, err)
	}
	uses, err := e.store.Uses(e.ctx)
	if err != nil || len(uses) != 1 {
		t.Fatalf("durable approvals: %+v %v", uses, err)
	}
	other, err := e.bridge.OpenRealm(e.ctx, "open-other", "abcdef0123456789abcdef0123456789")
	testcheck.NoError(t, err)
	_, err = e.bridge.Acquire(e.ctx, other.Token, request)
	testcheck.ErrorIs(t, err, frame.ErrInvalid, "a Realm acquired a member of another Realm")
	testcheck.ErrorIs(t, e.bridge.Admit(e.ctx, other.Token, executionExit(plan)), framehost.ErrStaleBinding, "other Realm took over an execution")
	for range 2 {
		testcheck.NoError(t, e.bridge.Prove(e.ctx, e.credentials.Token, acquired.Scope()))
		testcheck.ErrorIs(t, e.admitScope(acquired.Scope()), framehost.ErrStaleBinding, "released Use accepted")
	}
	uses, err = e.store.Uses(e.ctx)
	if err != nil || !uses[0].Released() {
		t.Fatalf("Use ACK preceded durable release: %+v %v", uses, err)
	}
}

func TestExitMustNameAScopeOfItsOwnExecution(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "state.db"), true)
	first, second := e.start("first"), e.start("second")
	_, acquired := e.acquire(first)
	for name, exited := range map[string]browser.ExitScope{
		"unknown execution":       {ExecutionID: "unissued"},
		"unknown Use":             {ExecutionID: first.ExecutionID, UseID: "unissued"},
		"another execution's Use": {ExecutionID: second.ExecutionID, UseID: acquired.ID},
	} {
		testcheck.ErrorIs(t, e.bridge.Prove(e.ctx, e.credentials.Token, exited), framehost.ErrStaleBinding, name)
	}
	testcheck.ErrorIs(t, e.admitScope(acquired.Scope()), nil, "a refused exit released the original Use")
}

func TestExecutionProofSettlesUnknownUseOnlyInOriginalExecution(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "store.db"), true)
	first := e.start("first")
	second := e.start("second")
	lost, err := e.bridge.Acquire(e.ctx, e.credentials.Token, e.selectionRequest(first))
	testcheck.NoError(t, err)
	_, live := e.acquire(second)
	proof := executionExit(first)
	testcheck.NoError(t, e.bridge.Prove(e.ctx, e.credentials.Token, proof))
	uses, err := e.store.Uses(e.ctx)
	testcheck.NoError(t, err)
	for _, use := range uses {
		if use.Approval.ID == lost.ID && !use.Released() {
			t.Fatal("unknown ACK Use leaked after original execution exit")
		}
		if use.Approval.ID == live.ID && use.Released() {
			t.Fatal("another execution's Use was released")
		}
	}
	testcheck.ErrorIs(t, e.admitScope(live.Scope()), nil, "independent execution was fenced")
	testcheck.ErrorIs(t, e.bridge.Prove(e.ctx, e.credentials.Token, proof), nil, "lost proof ACK could not be repeated")
}

func TestExactBindingChildKeepsOriginalParentExecutionOwner(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "store.db"), true)
	parentPlan := e.start("parent")
	providerPlan := e.start("provider")
	_, parent := e.acquire(parentPlan)
	root := frame.ExportRef{InstallationID: "provider", Release: e.plugin.Revision(), UnitID: "view", Export: "preview", Contract: e.first.Ref()}
	binding, err := e.host.Plan(e.ctx, framehost.PlanRequest{Realm: e.credentials.Realm, Roots: []frame.ExportRef{root}})
	testcheck.NoError(t, err)
	child, err := e.bridge.AcquirePlan(e.ctx, e.credentials.Token, e.command(), binding, parent.Scope())
	testcheck.NoError(t, err)
	if child.Owner != parent.Scope() || !slices.Equal(child.Objects, []string{"provider:preview"}) {
		t.Fatalf("child ownership was replaced by provider ownership: %+v", child)
	}
	testcheck.NoError(t, e.admitScope(child.Scope()))
	testcheck.NoError(t, e.bridge.Prove(e.ctx, e.credentials.Token, child.Scope()))
	testcheck.ErrorIs(t, e.admitScope(parent.Scope()), nil, "child close revoked parent")
	testcheck.NoError(t, e.bridge.Prove(e.ctx, e.credentials.Token, executionExit(parentPlan)))
	attempts, err := e.store.Attempts(e.ctx)
	testcheck.NoError(t, err)
	for _, record := range attempts {
		if record.Attempt.ID == providerPlan.ExecutionID && record.ExitProven() {
			t.Fatal("parent execution released independent provider execution")
		}
	}
}

func TestParentUseProofClosesUnknownDescendantWithoutClosingExecution(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "store.db"), true)
	parentPlan := e.start("parent")
	providerPlan := e.start("provider")
	_, parent := e.acquire(parentPlan)
	root := frame.ExportRef{InstallationID: "provider", Release: e.plugin.Revision(), UnitID: "view", Export: "preview", Contract: e.first.Ref()}
	binding, err := e.host.Plan(e.ctx, framehost.PlanRequest{Realm: e.credentials.Realm, Roots: []frame.ExportRef{root}})
	testcheck.NoError(t, err)
	child, err := e.bridge.AcquirePlan(e.ctx, e.credentials.Token, e.command(), binding, parent.Scope())
	testcheck.NoError(t, err)
	_, err = e.bridge.AcquirePlan(e.ctx, e.credentials.Token, e.command(), binding, child.Scope())
	testcheck.ErrorIs(t, err, framehost.ErrStaleBinding, "a Use without its Runtime took on another")
	testcheck.NoError(t, e.admitScope(child.Scope()))
	grandchild, err := e.bridge.AcquirePlan(e.ctx, e.credentials.Token, e.command(), binding, child.Scope())
	testcheck.NoError(t, err)
	_, unrelated := e.acquire(parentPlan)
	testcheck.ErrorIs(t, e.bridge.Prove(e.ctx, e.credentials.Token, parent.Scope()), nil, "parent actual exit could not settle the unobserved descendant")
	for _, acquired := range []browser.AcquiredUse{parent, child, grandchild} {
		use, err := e.store.Use(e.ctx, acquired.ID)
		testcheck.NoError(t, err)
		if !use.Released() {
			t.Fatalf("delegated Use remained pending: %s", acquired.ID)
		}
	}
	testcheck.NoError(t, e.admitScope(unrelated.Scope()))
	attempts, err := e.store.Attempts(e.ctx)
	testcheck.NoError(t, err)
	for _, attempt := range attempts {
		if (attempt.Attempt.ID == parentPlan.ExecutionID || attempt.Attempt.ID == providerPlan.ExecutionID) && attempt.ExitProven() {
			t.Fatal("Use proof released an execution")
		}
	}
}

func TestPublicationWithdrawalPreservesAcceptedUse(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "store.db"), true)
	plan := e.start("view")
	request := e.dynamicMember(plan)
	testcheck.NoError(t, e.bridge.Publish(e.ctx, e.credentials.Token, request))
	_, acquired := e.acquire(plan)
	if !slices.Contains(acquired.Objects, request.ObjectID) {
		t.Fatalf("dynamic Point was not captured: %+v", acquired.Objects)
	}
	testcheck.NoError(t, e.bridge.Withdraw(e.ctx, e.credentials.Token, request.Command))
	testcheck.ErrorIs(t, e.admitScope(acquired.Scope()), nil, "withdrawal revoked an already admitted Use")
	if snapshot := e.snapshot(e.first.Ref()); len(snapshot.Candidates) != 1 {
		t.Fatalf("withdrawn candidate remained visible: %+v", snapshot)
	}
	testcheck.NoError(t, e.bridge.Prove(e.ctx, e.credentials.Token, acquired.Scope()))
}

func TestExecutionExitCoversAcceptedPublicationWithoutSeparateWithdrawal(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "store.db"), true)
	plan := e.start("view")
	request := e.dynamicMember(plan)
	testcheck.NoError(t, e.bridge.Publish(e.ctx, e.credentials.Token, request))
	_, acquired := e.acquire(plan)
	if !slices.Contains(acquired.Objects, request.ObjectID) {
		t.Fatalf("dynamic object was not retained by its original Use: %+v", acquired)
	}
	proof := executionExit(plan)
	for range 2 {
		if err := e.bridge.Prove(e.ctx, e.credentials.Token, proof); err != nil {
			t.Fatalf("original execution exit: %v", err)
		}
	}
	testcheck.ErrorIs(t, e.admitScope(acquired.Scope()), framehost.ErrStaleBinding, "execution exit left its original delegated Use active")
	attempts, err := e.store.Attempts(e.ctx)
	if err != nil || len(attempts) != 1 || !attempts[0].ExitProven() {
		t.Fatalf("execution exit was acknowledged before its attempt released: %+v %v", attempts, err)
	}
	uses, err := e.store.Uses(e.ctx)
	if err != nil || len(uses) != 1 || !uses[0].Released() {
		t.Fatalf("execution exit was acknowledged before its Use released: %+v %v", uses, err)
	}
	if snapshot := e.snapshot(e.first.Ref()); len(snapshot.Candidates) != 0 {
		t.Fatalf("execution exit left its dynamic publication visible: %+v", snapshot)
	}
}

func controlBody(members string) string {
	return `{"protocol":"` + browser.Protocol + `",` + members + `}`
}

func TestControlHTTPAuthenticationAndStrictInput(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "store.db"), true)
	plan := e.start("http")
	call := func(token, body string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodPost, "/frame/control", bytes.NewBufferString(body))
		request.Header.Set("Authorization", "Bearer "+token)
		recorder := httptest.NewRecorder()
		e.bridge.Handler().ServeHTTP(recorder, request)
		return recorder
	}
	if response := call("invalid", controlBody(`"method":"poll","input":{}`)); response.Code != http.StatusUnauthorized {
		t.Fatalf("missing authentication: %d", response.Code)
	}
	if response := call(e.credentials.Token, controlBody(`"method":"poll","method":"acquire","input":{}`)); response.Code != http.StatusBadRequest {
		t.Fatalf("duplicate JSON key accepted: %d", response.Code)
	}
	if response := call(e.credentials.Token, controlBody(`"method":"poll","input":{"unknown":true}`)); response.Code != http.StatusBadRequest {
		t.Fatalf("unknown member accepted: %d", response.Code)
	}
	if response := controlReply(t, e.bridge, e.credentials.Token, "admit", executionExit(plan)); response.Code != http.StatusOK {
		t.Fatalf("actual HTTP plan admission: %d %s", response.Code, response.Body.String())
	}
	response := call(e.credentials.Token, `{"protocol":"another","method":"poll","input":{"unknown":true}}`)
	var problem browser.HTTPProblem
	testcheck.NoError(t, jsonv1.Unmarshal(response.Body.Bytes(), &problem))
	if response.Code != http.StatusConflict || problem.Code != "contract_mismatch" || !strings.Contains(problem.Message, "another control protocol") {
		t.Fatalf("Runtime of another protocol was not told so: %d %+v", response.Code, problem)
	}
}

type recoveryFixture struct {
	Credentials browser.Credentials `json:"credentials"`
	Plan        browser.LocalPlan   `json:"plan"`
	Use         browser.AcquiredUse `json:"use"`
}

func TestBridgeRecoveryHelper(t *testing.T) {
	path := os.Getenv("FRAME_BRIDGE_CRASH_DB")
	if path == "" {
		return
	}
	e := openBridge(t, path, false)
	plan := e.start("old")
	_, acquired := e.acquire(plan)
	if os.Getenv("FRAME_BRIDGE_DESTROYED") == "1" {
		testcheck.NoError(t, e.store.MarkRealmDestroyed(e.ctx, e.credentials.Realm))
	}
	if err := jsonv1.NewEncoder(os.Stdout).Encode(recoveryFixture{Credentials: e.credentials, Plan: plan, Use: acquired}); err != nil {
		os.Exit(4)
	}
	os.Exit(0)
}

func TestHostReconstructionAcceptsOriginalProofWithoutRecreation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "store.db")
	command := exec.Command(os.Args[0], "-test.run=^TestBridgeRecoveryHelper$")
	command.Env = append(os.Environ(), "FRAME_BRIDGE_CRASH_DB="+path)
	output, err := command.Output()
	if err != nil {
		t.Fatalf("helper: %v %s", err, output)
	}
	var fixture recoveryFixture
	testcheck.NoError(t, jsonv1.Unmarshal(output, &fixture))
	e := openBridge(t, path, false)
	t.Cleanup(func() { _ = e.store.Close() })
	credentials, err := e.bridge.ResumeRealm(e.ctx, fixture.Credentials.Realm, fixture.Credentials.ResumeToken)
	testcheck.NoError(t, err)
	_, err = e.bridge.Poll(e.ctx, fixture.Credentials.Token, browser.PollRequest{})
	testcheck.ErrorIs(t, err, framehost.ErrFenced, "credentials of the earlier Host still authenticated")
	reopened, err := e.bridge.OpenRealm(e.ctx, "open-test", fixture.Credentials.ResumeToken)
	if err != nil || reopened.Realm != fixture.Credentials.Realm {
		t.Fatalf("original open operation created another Realm: %+v %v", reopened, err)
	}
	held, err := e.bridge.Retained(e.ctx)
	testcheck.NoError(t, err)
	owed := make(map[browser.ExitScope]framehost.RealmID)
	for _, row := range held {
		owed[row.ExitScope] = row.Realm
	}
	if want := map[browser.ExitScope]framehost.RealmID{
		executionExit(fixture.Plan): credentials.Realm, fixture.Use.Scope(): credentials.Realm,
	}; !maps.Equal(owed, want) {
		t.Fatalf("obligations after Host reconstruction: %+v, want %+v", owed, want)
	}
	proof := executionExit(fixture.Plan)
	testcheck.NoError(t, e.bridge.Prove(e.ctx, credentials.Token, proof))
	projection, err := e.bridge.Poll(e.ctx, credentials.Token, browser.PollRequest{})
	if err != nil || !projection.Sealed || len(projection.Plans) != 0 || len(projection.Fences) != 0 {
		t.Fatalf("recovered Realm admits more than cleanup: %+v %v", projection, err)
	}
	dependencies, err := e.store.ExecutionDependencies(e.ctx)
	if err != nil || len(dependencies) != 0 {
		t.Fatalf("original delegated protection survived confirmed exit: %+v %v", dependencies, err)
	}
	_, err = e.bridge.Acquire(e.ctx, credentials.Token, browser.AcquireRequest{Command: e.command()})
	testcheck.ErrorIs(t, err, framehost.ErrFenced, "old Realm admitted work")
	if err := e.bridge.Prove(e.ctx, credentials.Token, proof); err != nil {
		t.Fatalf("repeated original proof: %v", err)
	}
}

func TestDocumentDestructionReleasesOnlyItsOriginalRealm(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "store.db"), true)
	ordinary := e.start("shared")
	_, ordinaryUse := e.acquire(ordinary)
	credentials, err := e.bridge.OpenRealm(e.ctx, "owned", "fedcba9876543210fedcba9876543210")
	testcheck.NoError(t, err)
	owned := *e
	owned.credentials, owned.plans = credentials, nil
	local, done := owned.beginInstalledActivation("shared")
	testcheck.NoError(t, owned.bridge.Ready(owned.ctx, credentials.Token, owned.readyReport(local)))
	testcheck.NoError(t, <-done)
	_, localUse := owned.acquire(local)
	testcheck.NoError(t, e.bridge.SealRealm(e.ctx, credentials.Token))
	assertRetained := func(expected map[browser.ExitScope]framehost.RealmID) {
		t.Helper()
		obligations, err := e.bridge.Retained(e.ctx)
		if err != nil || len(obligations) != len(expected) {
			t.Fatalf("outstanding obligations: %+v, %v", obligations, err)
		}
		for _, obligation := range obligations {
			if expected[obligation.ExitScope] != obligation.Realm || len(obligation.Releases) != 1 || obligation.Releases[0].InstallationID != "shared" || obligation.Releases[0].Release != e.plugin.Revision() {
				t.Fatalf("unexpected retained obligation: %+v", obligation)
			}
		}
	}
	assertRetained(map[browser.ExitScope]framehost.RealmID{
		executionExit(local): credentials.Realm, localUse.Scope(): credentials.Realm,
		executionExit(ordinary): e.credentials.Realm, ordinaryUse.Scope(): e.credentials.Realm,
	})
	for range 2 {
		testcheck.NoError(t, e.bridge.DocumentDestroyed(e.ctx, credentials.Realm))
	}
	_, err = e.bridge.ResumeRealm(e.ctx, credentials.Realm, credentials.ResumeToken)
	testcheck.ErrorIs(t, err, framehost.ErrFenced, "destroyed document resumed")
	assertRetained(map[browser.ExitScope]framehost.RealmID{executionExit(ordinary): e.credentials.Realm, ordinaryUse.Scope(): e.credentials.Realm})
	testcheck.ErrorIs(t, e.admitScope(ordinaryUse.Scope()), nil, "same installation lost its independent live Use")
	testcheck.NoError(t, e.host.WaitInstanceRetired(e.ctx, local.ExecutionID))
	record, err := e.store.Attempt(e.ctx, local.ExecutionID)
	if err != nil || !record.ExitProven() || record.Proof.Kind != "browser-document-destroyed" {
		t.Fatalf("wrong original proof: %+v %v", record, err)
	}
	var witnessed framehost.RealmID
	if err := jsonv1.Unmarshal(record.Proof.Evidence, &witnessed); err != nil || witnessed != credentials.Realm {
		t.Fatalf("wrong document generation: %+v %v", witnessed, err)
	}
}

func TestDocumentDestructionLeavesRecoveryForOtherRealms(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "store.db"), true)
	credentials, err := e.bridge.OpenRealm(e.ctx, "earlier", "0123456789abcdef0123456789abcdef")
	testcheck.NoError(t, err)
	previous := *e
	previous.credentials = credentials
	plan := previous.start("previous-document")
	_, use := previous.acquire(plan)
	defer func() { testcheck.Check(t, e.bridge.DocumentDestroyed(e.ctx, credentials.Realm)) }()
	testcheck.NoError(t, e.store.MarkRealmDestroyed(e.ctx, credentials.Realm))

	current, err := e.bridge.OpenRealm(e.ctx, "current", "fedcba9876543210fedcba9876543210")
	testcheck.NoError(t, err)
	testcheck.NoError(t, e.bridge.DocumentDestroyed(e.ctx, current.Realm))
	attempt, err := e.store.Attempt(e.ctx, plan.ExecutionID)
	testcheck.NoError(t, err)
	approval, err := e.store.Use(e.ctx, use.ID)
	testcheck.NoError(t, err)
	if attempt.ExitProven() || approval.Released() {
		t.Error("the unrelated document acknowledged an execution or Use belonging to an earlier witness")
	}
}

func TestTheNextHostSettlesADestroyedDocument(t *testing.T) {
	for name, environment := range map[string][]string{
		"destroyed before the Host ended":  {"FRAME_BRIDGE_DESTROYED=1"},
		"destroyed after the Host started": nil,
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "store.db")
			command := exec.Command(os.Args[0], "-test.run=^TestBridgeRecoveryHelper$")
			command.Env = append(append(os.Environ(), "FRAME_BRIDGE_CRASH_DB="+path), environment...)
			output, err := command.Output()
			if err != nil {
				t.Fatalf("original host: %v %s", err, output)
			}
			var original recoveryFixture
			testcheck.NoError(t, jsonv1.Unmarshal(output, &original))

			e := openBridge(t, path, true)
			if environment == nil {
				testcheck.NoError(t, e.bridge.DocumentDestroyed(e.ctx, original.Credentials.Realm))
			}
			_, err = e.bridge.OpenRealm(e.ctx, "open-test", original.Credentials.ResumeToken)
			testcheck.ErrorIs(t, err, framehost.ErrFenced, "replayed original opening of a destroyed Realm")
			outstanding, err := e.bridge.Retained(e.ctx)
			if err != nil || len(outstanding) != 0 {
				t.Fatalf("retained after the document was destroyed: %+v %v", outstanding, err)
			}
			attempt, err := e.store.Attempt(e.ctx, original.Plan.ExecutionID)
			if err != nil || !attempt.ExitProven() || attempt.Proof.Kind != "browser-document-destroyed" {
				t.Fatalf("original execution: %+v %v", attempt, err)
			}
			if use, err := e.store.Use(e.ctx, original.Use.ID); err != nil || !use.Released() {
				t.Fatalf("original Use: %+v %v", use, err)
			}
		})
	}
}

func TestBridgeRequiresSQLiteHostAuthority(t *testing.T) {
	host, err := framehost.New(t.Context(), framehost.Config{})
	testcheck.NoError(t, err)
	defer host.Close(t.Context())
	_, err = browser.NewBridge(t.Context(), browser.BridgeConfig{Host: host, Source: testModules{}})
	testcheck.ErrorIs(t, err, frame.ErrInvalid, "volatile host opened a browser bridge")
}

func TestBridgeRejectsUnusableConfiguration(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "state.sqlite"), true)
	_, err := browser.NewBridge(t.Context(), browser.BridgeConfig{Host: e.host, Source: (*testModules)(nil)})
	testcheck.ErrorIs(t, err, frame.ErrInvalid, "nil module source")
	type remote struct{ browser.RemoteSource }
	_, err = browser.NewBridge(t.Context(), browser.BridgeConfig{Host: e.host, Source: testModules{}, Remote: (*remote)(nil)})
	testcheck.ErrorIs(t, err, frame.ErrInvalid, "nil remote source")
	service, err := frame.NewContract[string]("test.service", "1")
	testcheck.NoError(t, err)
	for _, test := range []struct {
		name   string
		points []frame.ContractRef
	}{
		{name: "invalid reference", points: []frame.ContractRef{{}}},
		{name: "service contract", points: []frame.ContractRef{service.Ref()}},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, err := browser.NewBridge(t.Context(), browser.BridgeConfig{Host: e.host, Source: testModules{}, Points: test.points})
			testcheck.ErrorIs(t, err, frame.ErrInvalid, "unusable point configuration was admitted")
		})
	}
	for _, points := range [][]frame.ContractRef{nil, {e.first.Ref(), e.second.Ref()}} {
		_, err := browser.NewBridge(t.Context(), browser.BridgeConfig{Host: e.host, Source: testModules{}, Points: points})
		testcheck.ErrorIs(t, err, nil, "valid point configuration was refused")
	}
}

func TestWaitingPollHoldsAnObservedProjectionUntilItsPlansOrFencesChange(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "poll.sqlite"), true)
	credentials, err := e.bridge.OpenRealm(e.ctx, "wait-realm", "0123456789abcdef0123456789abcdef")
	testcheck.NoError(t, err)
	e.credentials = credentials
	held := func(observed browser.Poll) {
		t.Helper()
		idle, cancel := context.WithTimeout(e.ctx, 80*time.Millisecond)
		defer cancel()
		_, err := e.bridge.Poll(idle, credentials.Token, browser.PollRequest{After: observed.Revision})
		testcheck.ErrorIs(t, err, context.DeadlineExceeded, "observed projection was returned again before it changed")
	}
	type observation struct {
		poll browser.Poll
		err  error
	}
	next := func(observed browser.Poll) <-chan observation {
		received := make(chan observation, 1)
		go func() {
			poll, err := e.bridge.Poll(e.ctx, credentials.Token, browser.PollRequest{After: observed.Revision})
			received <- observation{poll, err}
		}()
		return received
	}
	empty, err := e.bridge.Poll(e.ctx, credentials.Token, browser.PollRequest{})
	testcheck.NoError(t, err)
	held(empty)
	plans := next(empty)
	_, activated := e.beginUnitActivation("view")
	observed := <-plans
	if observed.err != nil || len(observed.poll.Plans) != 1 {
		t.Fatalf("plan=%+v error=%v", observed.poll, observed.err)
	}
	plan := observed.poll.Plans[0]
	held(observed.poll)
	e.admit(plan)
	testcheck.NoError(t, e.bridge.Ready(e.ctx, credentials.Token, e.readyReport(plan)))
	testcheck.NoError(t, <-activated)
	plans = next(observed.poll)
	_, cancelled := e.beginUnitActivation("cancelled")
	observed = <-plans
	if observed.err != nil || len(observed.poll.Plans) != 1 {
		t.Fatalf("plan=%+v error=%v", observed.poll, observed.err)
	}
	withdrawal := next(observed.poll)
	testcheck.NoError(t, e.host.RetireInstance(e.ctx, observed.poll.Plans[0].ExecutionID))
	testcheck.Error(t, <-cancelled, "retired preparation succeeded")
	observed = <-withdrawal
	if observed.err != nil || len(observed.poll.Plans) != 0 {
		t.Fatalf("withdrawn plan=%+v error=%v", observed.poll, observed.err)
	}
	fences := next(observed.poll)
	testcheck.NoError(t, e.bridge.SealRealm(e.ctx, credentials.Token))
	observed = <-fences
	if observed.err != nil || len(observed.poll.Fences) != 1 || observed.poll.Fences[0] != executionExit(plan) {
		t.Fatalf("fence=%+v error=%v", observed.poll, observed.err)
	}
	held(observed.poll)
}

func TestControlHTTPRejectsInvalidShapeBeforeDispatch(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "state.sqlite"), true)
	credentials, err := e.bridge.OpenRealm(e.ctx, "http-shape", "0123456789abcdef0123456789abcdef")
	testcheck.NoError(t, err)
	e.credentials = credentials
	acquire := func(members string) string {
		return controlBody(`"method":"acquire","input":{"command":{"slot":0,"turn":1},"reads":[]` + members + `}`)
	}
	owner := `,"owner":{"executionId":"unavailable"}`
	cases := []struct {
		name string
		body string
	}{
		{"null envelope", `null`},
		{"missing protocol", `{"method":"poll","input":{}}`},
		{"missing method", controlBody(`"input":{}`)},
		{"null method", controlBody(`"method":null,"input":{}`)},
		{"wrong method type", controlBody(`"method":1,"input":{}`)},
		{"unknown method", controlBody(`"method":"unknown","input":{}`)},
		{"missing input", controlBody(`"method":"poll"`)},
		{"unknown envelope field", controlBody(`"method":"poll","input":{},"extra":true`)},
		{"null poll", controlBody(`"method":"poll","input":null`)},
		{"wrong poll type", controlBody(`"method":"poll","input":[]`)},
		{"unknown poll field", controlBody(`"method":"poll","input":{"extra":true}`)},
		{"missing selections", acquire(owner)},
		{"null selections", acquire(owner + `,"selections":null`)},
		{"wrong selections type", acquire(owner + `,"selections":{}`)},
		{"null selection", acquire(owner + `,"selections":[null]`)},
		{"missing owner", acquire(`,"selections":[]`)},
		{"unknown exit scope", controlBody(`"method":"prove","input":{"executionId":"unavailable","publicationId":"invented"}`)},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodPost, "/control", bytes.NewBufferString(test.body))
			request.Header.Set("Authorization", "Bearer "+credentials.Token)
			response := httptest.NewRecorder()
			e.bridge.Handler().ServeHTTP(response, request)
			var problem browser.HTTPProblem
			testcheck.NoError(t, jsonv1.Unmarshal(response.Body.Bytes(), &problem))
			if response.Code != http.StatusBadRequest || problem.Code != "invalid_plan" {
				t.Fatalf("invalid request admitted: status=%d body=%s", response.Code, response.Body.String())
			}
		})
	}
	if response := controlReply(t, e.bridge, credentials.Token, "poll", browser.PollRequest{}); response.Code != http.StatusOK {
		t.Fatalf("valid empty input refused: status=%d body=%s", response.Code, response.Body.String())
	}
}

func TestUnknownOutcomeIsNotReportedAsARefusal(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "state.sqlite"), true)
	plan := e.start("view")
	const cause = "the disk is full"
	e.host.Admission().RequireRecovery(errors.Join(frame.ErrInvalid, sqlite.ErrIndeterminate, errors.New(cause)))
	response := controlReply(t, e.bridge, e.credentials.Token, "admit", executionExit(plan))
	if !strings.Contains(e.log.String(), cause) || strings.Contains(response.Body.String(), cause) {
		t.Errorf("the cause belongs only in the log: log=%q, answer=%s", e.log, response.Body)
	}
	testcheck.NoError(t, e.host.Admission().Recover(e.ctx, func(context.Context) error { return nil }))
	var problem browser.HTTPProblem
	testcheck.NoError(t, jsonv1.Unmarshal(response.Body.Bytes(), &problem))
	testcheck.Equal(t, problem.Code, "outcome_unknown", "refusal joined to an unknown outcome")
}

func TestAPageLearnsItsOwnMistakesAndTheHostLogsOtherCauses(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "state.sqlite"), true)
	request := e.dynamicMember(e.start("publisher"))
	testcheck.NoError(t, e.bridge.Publish(e.ctx, e.credentials.Token, request))
	ask := func(ctx context.Context, method, input string) browser.HTTPProblem {
		e.log.Reset()
		ask := httptest.NewRequestWithContext(ctx, http.MethodPost, "/control", strings.NewReader(controlBody(`"method":"`+method+`","input":`+input)))
		ask.Header.Set("Authorization", "Bearer "+e.credentials.Token)
		response := httptest.NewRecorder()
		e.bridge.Handler().ServeHTTP(response, ask)
		var problem browser.HTTPProblem
		testcheck.NoError(t, jsonv1.Unmarshal(response.Body.Bytes(), &problem))
		return problem
	}
	if problem := ask(e.ctx, "admit", `{"useId":"use"}`); !strings.Contains(problem.Message, "executionId") || e.log.Len() != 0 {
		t.Errorf("a mistake of the page: answer=%+v, log=%q", problem, e.log)
	}
	request.Command = e.command()
	repeated, err := jsonv1.Marshal(request)
	testcheck.NoError(t, err)
	if problem := ask(e.ctx, "publish", string(repeated)); problem.Code != "invalid_plan" || strings.Contains(problem.Message, request.Export.Name) ||
		!strings.Contains(e.log.String(), "level=WARN") || !strings.Contains(e.log.String(), request.Export.Name) {
		t.Errorf("a refusal by the Host: answer=%+v, log=%q", problem, e.log)
	}
	left, leave := context.WithCancel(e.ctx)
	leave()
	if problem := ask(left, "poll", `{}`); problem.Code != "unavailable" || e.log.Len() != 0 {
		t.Errorf("a page that has left: answer=%+v, log=%q", problem, e.log)
	}
	server := browser.NewWorkbenchServer(e.bridge.Handler())
	requests := server.BaseContext(nil)
	testcheck.NoError(t, server.Shutdown(e.ctx))
	<-requests.Done()
	if problem := ask(requests, "poll", `{}`); problem.Code != "unavailable" || !strings.Contains(problem.Message, "shutting down") || e.log.Len() != 0 {
		t.Errorf("a page that stays when the server ends: answer=%+v, log=%q", problem, e.log)
	}
}

type failingBody struct{ err error }

func (b failingBody) Read([]byte) (int, error) { return 0, b.err }

func TestControlHTTPSeparatesReadFailureFromByteLimit(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "state.sqlite"), true)
	credentials, err := e.bridge.OpenRealm(e.ctx, "http-read", "0123456789abcdef0123456789abcdef")
	testcheck.NoError(t, err)
	for _, test := range []struct {
		name   string
		body   io.Reader
		status int
	}{
		{"interrupted body", failingBody{io.ErrUnexpectedEOF}, http.StatusBadRequest},
		{"oversized body", bytes.NewReader(bytes.Repeat([]byte(" "), 8<<20)), http.StatusRequestEntityTooLarge},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodPost, "/control", test.body)
			request.Header.Set("Authorization", "Bearer "+credentials.Token)
			response := httptest.NewRecorder()
			e.bridge.Handler().ServeHTTP(response, request)
			if response.Code != test.status {
				t.Fatalf("status=%d, want %d: %s", response.Code, test.status, response.Body.String())
			}
		})
	}
}

func TestControlResponsesMatchGeneratedRuntime(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "state.sqlite"), true)
	var samples []struct {
		Method string            `json:"method"`
		Body   jsonv1.RawMessage `json:"body"`
	}
	capture := func(method string, input any) jsonv1.RawMessage {
		t.Helper()
		response := controlReply(t, e.bridge, e.credentials.Token, method, input)
		if response.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", method, response.Code, response.Body.String())
		}
		sample := struct {
			Method string            `json:"method"`
			Body   jsonv1.RawMessage `json:"body"`
		}{Method: method, Body: bytes.Clone(response.Body.Bytes())}
		samples = append(samples, sample)
		return sample.Body
	}
	plan, activated := e.beginActivation("component")
	capture("poll", browser.PollRequest{})
	capture("admit", executionExit(plan))
	capture("ready", e.readyReport(plan))
	testcheck.NoError(t, <-activated)
	capture("poll", browser.PollRequest{})
	capture("snapshot", []frame.ContractRef{e.first.Ref()})
	var acquired browser.AcquiredUse
	testcheck.NoError(t, jsonv1.Unmarshal(capture("acquire", e.selectionRequest(plan)), &acquired))
	capture("admit", acquired.Scope())
	dynamic := e.dynamicMember(plan)
	capture("publish", dynamic)
	capture("withdraw", dynamic.Command)
	capture("prove", acquired.Scope())

	var err error
	e.plugin, err = frame.Define(frame.Definition{Revision: framevalue.Hash([]byte("no-export-unit")), Units: []frame.Unit{{Declaration: frame.UnitDeclaration{ID: "view", Profile: frame.BrowserJS}}}})
	testcheck.NoError(t, err)
	plan, activated = e.pendingUnit("no-exports")
	var received browser.Poll
	testcheck.NoError(t, jsonv1.Unmarshal(capture("poll", browser.PollRequest{}), &received))
	if len(received.Plans) != 1 || received.Plans[0].ExecutionID != plan.ExecutionID {
		t.Fatalf("missing pending plan for unit without exports: %+v", received)
	}
	plan = received.Plans[0]
	e.admit(plan)
	capture("ready", e.readyReport(plan))
	testcheck.NoError(t, <-activated)

	var generated bytes.Buffer
	testcheck.NoError(t, browser.WriteControlProtocol(io.Discard, &generated))
	module := filepath.Join(t.TempDir(), "protocol.generated.ts")
	testcheck.NoError(t, os.WriteFile(module, generated.Bytes(), 0o600))
	input, err := jsonv1.Marshal(samples)
	testcheck.NoError(t, err)
	command := exec.CommandContext(t.Context(), "node", "--import", "../../scripts/testdata/sdk-source.mjs", "--input-type=module", "-e", `
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { pathToFileURL } from "node:url";
const { decodeControlOutput } = await import(pathToFileURL(process.argv[1]));
for (const { method, body } of JSON.parse(readFileSync(0, "utf8")))
  assert.doesNotThrow(() => decodeControlOutput(method, body), method + ": " + JSON.stringify(body));
`, module)
	command.Stdin = bytes.NewReader(input)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("actual Handler replies failed runtime admission: %s\n%v", output, err)
	}
}

func TestShutdownCompletesAPollAndClosesABrowserPreconnect(t *testing.T) {
	entered := make(chan struct{})
	server := browser.NewWorkbenchServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		<-r.Context().Done()
		w.WriteHeader(http.StatusNoContent)
	}))
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	testcheck.NoError(t, err)
	accepted := make(chan struct{}, 2)
	observe := server.ConnState
	server.ConnState = func(c net.Conn, state http.ConnState) {
		observe(c, state)
		if state == http.StateNew {
			accepted <- struct{}{}
		}
	}
	served := make(chan error, 1)
	go func() { served <- server.Serve(listener) }()
	t.Cleanup(func() {
		_ = server.Close()
		if err := <-served; !errors.Is(err, http.ErrServerClosed) {
			t.Error(err)
		}
	})
	reply := make(chan error, 1)
	go func() {
		response, err := http.Get("http://" + listener.Addr().String())
		if err == nil {
			if response.StatusCode != http.StatusNoContent {
				t.Errorf("poll returned %s", response.Status)
			}
			err = response.Body.Close()
		}
		reply <- err
	}()
	<-entered
	<-accepted
	preconnect, err := net.Dial("tcp", listener.Addr().String())
	testcheck.NoError(t, err)
	defer preconnect.Close()
	<-accepted

	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	testcheck.NoError(t, server.Shutdown(ctx))
	testcheck.NoError(t, <-reply)
	_, err = preconnect.Read(make([]byte, 1))
	testcheck.ErrorIs(t, err, io.EOF, "preconnected socket after shutdown")
}

func TestServeDeliversAnAdmittedPollAfterItsOwnerStops(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	testcheck.NoError(t, err)
	entered := make(chan struct{})
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	served := make(chan error, 1)
	go func() {
		served <- browser.ServeWorkbench(ctx, listener, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			close(entered)
			<-r.Context().Done()
			w.WriteHeader(http.StatusNoContent)
		}))
	}()
	reply := make(chan error, 1)
	go func() {
		response, err := http.Get("http://" + listener.Addr().String())
		if err == nil {
			if response.StatusCode != http.StatusNoContent {
				err = errors.New("poll returned " + response.Status)
			}
			err = errors.Join(err, response.Body.Close())
		}
		reply <- err
	}()
	<-entered
	stop()
	testcheck.ErrorIs(t, <-reply, nil, "admitted poll lost its reply")
	testcheck.ErrorIs(t, <-served, nil, "Serve after its owner stopped")
}
