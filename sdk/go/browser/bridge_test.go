package browser_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go"
	"github.com/Tangerg/frame/sdk/go/browser"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	"github.com/Tangerg/frame/sdk/go/sqlite"
	"github.com/Tangerg/frame/sdk/go/value"
)

type testMetadata struct {
	Label string `json:"label"`
}
type testModules struct{}

func (testModules) Module(context.Context, framehost.UnitBinding) (browser.Artifact, error) {
	return browser.Artifact{Path: "/plugins/test.js", Digest: value.Hash([]byte("test-module"))}, nil
}

type bridgeEnvironment struct {
	t           *testing.T
	ctx         context.Context
	store       sqlite.Store
	host        framehost.Host
	bridge      *browser.Bridge
	credentials browser.Credentials
	first       framehost.Point[testMetadata, browser.Object]
	second      framehost.Point[testMetadata, browser.Object]
	plans       []browser.LocalPlan
	plugin      *framehost.Plugin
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
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	admission := framehost.NewAdmission()
	storeConfig.Admission = admission
	store, err := sqlite.Open(ctx, storeConfig)
	testcheck.NoError(t, err)
	host, err := framehost.New(context.Background(), framehost.Config{Authority: store})
	testcheck.NoError(t, err)
	first, err := framehost.NewPoint[testMetadata, browser.Object]("test.preview", "1")
	testcheck.NoError(t, err)
	second, err := framehost.NewPoint[testMetadata, browser.Object]("test.theme", "1")
	testcheck.NoError(t, err)
	testcheck.NoError(t, host.Register(first, second))
	config := browser.BridgeConfig{Host: host, Source: testModules{}, Points: []framehost.ContractRef{first.Ref(), second.Ref()}}
	if configure != nil {
		configure(&config)
	}
	bridge, err := browser.NewBridge(t.Context(), config)
	testcheck.NoError(t, err)
	testcheck.NoError(t, host.RegisterDriver(bridge))
	plugin, err := framehost.Define(framehost.Definition{Revision: value.Hash([]byte("test-browser-plugin")), Units: []framehost.Unit{{Declaration: framehost.UnitDeclaration{ID: "view", Profile: framehost.BrowserJS, Exports: []framehost.ExportDeclaration{{Name: "preview", Contract: first.Ref()}, {Name: "theme", Contract: second.Ref()}}}}}})
	testcheck.NoError(t, err)
	e := &bridgeEnvironment{t: t, ctx: ctx, store: store, host: host, bridge: bridge, first: first, second: second, plugin: plugin}
	if cleanup {
		t.Cleanup(func() {
			for _, plan := range e.plans {
				ack, err := bridge.Prove(e.ctx, e.credentials.Token, executionProof(plan))
				if err != nil || !ack.Recorded {
					t.Errorf("execution proof: %+v %v", ack, err)
					continue
				}
				if err := host.WaitInstanceRetired(e.ctx, plan.Execution.ID); err != nil {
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
	if _, err := e.host.Install(e.ctx, framehost.InstallationConfig{ID: framehost.InstallationID(id), Plugin: e.plugin, Configuration: []byte(`{"privateCredential":"must-not-reach-js"}`), Enabled: true}); err != nil {
		e.t.Fatal(err)
	}
	return e.beginInstalledActivation(id)
}

func (e *bridgeEnvironment) beginInstalledActivation(id string) (browser.LocalPlan, <-chan error) {
	e.t.Helper()
	root := framehost.ExportRef{InstallationID: framehost.InstallationID(id), Release: e.plugin.Revision(), UnitID: "view", Export: "preview", Contract: e.first.Ref()}
	wait, done := e.startActivation(func() error {
		_, err := e.host.ActivateIn(e.ctx, e.credentials.Realm, root)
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

func (e *bridgeEnvironment) waitForPlan(ctx context.Context, id framehost.InstallationID) (browser.LocalPlan, error) {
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
		object := browser.ObjectRef{Export: browser.LocalExport{InstanceID: plan.Execution.ID, Name: declaration.Name, Contract: declaration.Contract}, ObjectID: id + ":" + declaration.Name}
		prepared := browser.PreparedObject{Object: object}
		if declaration.Contract.Kind == framehost.PointKind {
			prepared.MetadataJSON = `{"label":"` + id + `"}`
		}
		objects = append(objects, prepared)
	}
	return browser.ReadyReport{OperationID: "ready:" + id, Authority: plan.Authority, Realm: plan.Realm, Execution: plan.Execution, Objects: objects}
}

func (e *bridgeEnvironment) start(id string) browser.LocalPlan {
	e.t.Helper()
	plan, done := e.beginActivation(id)
	result, err := e.bridge.Ready(e.ctx, e.credentials.Token, e.readyReport(plan))
	if err != nil || result.Decision != browser.Accepted {
		e.t.Fatalf("ready: %+v %v", result, err)
	}
	if err := <-done; err != nil {
		e.t.Fatal(err)
	}
	return plan
}

func (e *bridgeEnvironment) admit(plan browser.LocalPlan) {
	e.t.Helper()
	result, err := e.bridge.AdmitPlan(e.ctx, e.credentials.Token, plan)
	if err != nil || result.Decision != browser.PlanAdmitted || result.Authority != e.credentials.Authority || result.Realm != plan.Realm || result.Execution != plan.Execution {
		e.t.Fatalf("admit original plan: %+v %v", result, err)
	}
	e.plans = append(e.plans, plan)
}

func (e *bridgeEnvironment) selectionRequest(plan browser.LocalPlan, operation string) browser.AcquireRequest {
	e.t.Helper()
	snapshot, err := e.bridge.Snapshot(e.ctx, e.credentials.Token, snapshotRequest(e.first.Ref().Name, e.second.Ref().Name))
	if err != nil {
		e.t.Fatal(err)
	}
	request := browser.AcquireRequest{OperationID: operation, SnapshotID: snapshot.ID, Execution: plan.Execution, Selections: []browser.Selection{}}
	for _, point := range snapshot.Points {
		tokens := []string{}
		for _, candidate := range point.Candidates {
			if candidate.Source.InstallationID == plan.Unit.Source.InstallationID {
				tokens = append(tokens, candidate.Token)
			}
		}
		request.Selections = append(request.Selections, browser.Selection{Point: point.Point, Candidates: tokens, Rule: "test/all/1"})
	}
	return request
}

func (e *bridgeEnvironment) acquire(plan browser.LocalPlan, operation string) (browser.AcquireRequest, browser.UseGrant) {
	e.t.Helper()
	request := e.selectionRequest(plan, operation)
	grant, err := e.bridge.Acquire(e.ctx, e.credentials.Token, request)
	if err != nil {
		e.t.Fatal(err)
	}
	if grant.OperationID != request.OperationID || grant.ParentUseID != request.ParentUseID {
		e.t.Fatalf("grant lost its original operation or parent: %+v", grant)
	}
	return request, grant
}

func executionProof(plan browser.LocalPlan) browser.CloseProof {
	return browser.CloseProof{CloseID: "close:" + plan.Execution.ID, Authority: plan.Authority, Realm: plan.Realm, Execution: plan.Execution, ScopeID: plan.ScopeID, ScopeGeneration: plan.ScopeGeneration, ScopeKind: browser.ExecutionScope, Instances: []string{plan.Execution.ID}, Status: frame.ResourceReleased}
}
func useProof(plan browser.LocalPlan, grant browser.UseGrant) browser.CloseProof {
	proof := executionProof(plan)
	proof.CloseID = "close:" + grant.ID
	proof.ScopeKind = browser.UseScope
	proof.UseID = grant.ID
	proof.Instances = []string{}
	for _, object := range grant.Objects {
		if !slices.Contains(proof.Instances, object.Export.InstanceID) {
			proof.Instances = append(proof.Instances, object.Export.InstanceID)
		}
	}
	return proof
}

func TestBridgeExactPlanCaptureUseAndProof(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "store.db"), true)
	plan := e.start("first")
	testcheck.Equal(t, plan.Unit.ConfigurationJSON, "{}", "opaque installation configuration was sent to the Realm")
	wire, err := json.Marshal(plan)
	testcheck.NoError(t, err)
	privateDigest := value.Hash([]byte(`{"privateCredential":"must-not-reach-js"}`))
	if bytes.Contains(wire, []byte("must-not-reach-js")) || bytes.Contains(wire, []byte(privateDigest.String())) {
		t.Fatal("plan exposed the private installation configuration or its digest")
	}
	otherVersion := plan
	otherVersion.Protocol = "unrecognized-control"
	_, err = e.bridge.AdmitPlan(e.ctx, e.credentials.Token, otherVersion)
	testcheck.ErrorIs(t, err, framehost.ErrStaleBinding, "different control protocol admitted")
	forged := plan
	forged.ApprovalToken = "not-the-original"
	_, err = e.bridge.AdmitPlan(e.ctx, e.credentials.Token, forged)
	testcheck.ErrorIs(t, err, framehost.ErrStaleBinding, "forged plan accepted")
	request, grant := e.acquire(plan, "first-use")
	if len(grant.Objects) != 2 {
		t.Fatalf("multi-Point capture lost objects: %+v", grant)
	}
	repeated, err := e.bridge.Acquire(e.ctx, e.credentials.Token, request)
	if err != nil || repeated.ID != grant.ID {
		t.Fatalf("lost ACK created another Use: %+v %v", repeated, err)
	}
	uses, err := e.store.Uses(e.ctx)
	if err != nil || len(uses) != 1 {
		t.Fatalf("durable approvals: %+v %v", uses, err)
	}
	other, err := e.bridge.OpenRealm(e.ctx, "open-other", "abcdef0123456789abcdef0123456789")
	testcheck.NoError(t, err)
	_, err = e.bridge.Acquire(e.ctx, other.Token, request)
	testcheck.ErrorIs(t, err, sqlite.ErrConflict, "other Realm observed original grant")
	proof := useProof(plan, grant)
	wrong := proof
	wrong.ScopeGeneration = "999"
	_, err = e.bridge.Prove(e.ctx, e.credentials.Token, wrong)
	testcheck.ErrorIs(t, err, framehost.ErrStaleBinding, "wrong generation released Use")
	ack, err := e.bridge.Prove(e.ctx, e.credentials.Token, proof)
	if err != nil || !ack.Recorded {
		t.Fatalf("proof: %+v %v", ack, err)
	}
	testcheck.Error(t, e.bridge.ValidateUse(e.ctx, e.credentials.Token, grant), "released Use accepted")
	_, err = e.bridge.Prove(e.ctx, e.credentials.Token, proof)
	testcheck.NoError(t, err)
	changed := proof
	changed.CloseID = "another-close"
	_, err = e.bridge.Prove(e.ctx, e.credentials.Token, changed)
	testcheck.ErrorIs(t, err, sqlite.ErrConflict, "second exit replaced original")
	uses, err = e.store.Uses(e.ctx)
	if err != nil || !uses[0].Released() {
		t.Fatalf("Use ACK preceded durable release: %+v %v", uses, err)
	}
}

func TestOriginalCloseCannotSettleTwoUsesOnOneExecution(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "state.db"), true)
	plan := e.start("first")
	_, first := e.acquire(plan, "first-use")
	_, second := e.acquire(plan, "second-use")
	original := useProof(plan, first)
	_, err := e.bridge.Prove(e.ctx, e.credentials.Token, original)
	testcheck.NoError(t, err)
	other := useProof(plan, second)
	reused := other
	reused.CloseID = original.CloseID
	_, err = e.bridge.Prove(e.ctx, e.credentials.Token, reused)
	testcheck.ErrorIs(t, err, sqlite.ErrConflict, "one close settled another use")
	testcheck.ErrorIs(t, e.bridge.ValidateUse(e.ctx, e.credentials.Token, second), nil, "the second use lost its protection")
	_, err = e.bridge.Prove(e.ctx, e.credentials.Token, other)
	testcheck.NoError(t, err)
}

func TestExecutionProofSettlesUnknownGrantOnlyInOriginalExecution(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "store.db"), true)
	first := e.start("first")
	second := e.start("second")
	_, lostGrant := e.acquire(first, "lost-ack")
	_, liveGrant := e.acquire(second, "live-ack")
	proof := executionProof(first)
	_, err := e.bridge.Prove(e.ctx, e.credentials.Token, proof)
	testcheck.NoError(t, err)
	uses, err := e.store.Uses(e.ctx)
	testcheck.NoError(t, err)
	for _, use := range uses {
		if use.Approval.ID == lostGrant.ID && !use.Released() {
			t.Fatal("unknown ACK Use leaked after original execution exit")
		}
		if use.Approval.ID == liveGrant.ID && use.Released() {
			t.Fatal("another execution's Use was released")
		}
	}
	testcheck.ErrorIs(t, e.bridge.ValidateUse(e.ctx, e.credentials.Token, liveGrant), nil, "independent execution was fenced")
	_, err = e.bridge.Prove(e.ctx, e.credentials.Token, proof)
	testcheck.ErrorIs(t, err, nil, "lost proof ACK could not be repeated")
}

func TestExactBindingChildKeepsOriginalParentExecutionOwner(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "store.db"), true)
	parentPlan := e.start("parent")
	providerPlan := e.start("provider")
	_, parent := e.acquire(parentPlan, "parent-use")
	root := framehost.ExportRef{InstallationID: "provider", Release: e.plugin.Revision(), UnitID: "view", Export: "preview", Contract: e.first.Ref()}
	binding, err := e.host.PlanWith(e.ctx, e.credentials.Realm, nil, root)
	testcheck.NoError(t, err)
	child, err := e.bridge.AcquirePlan(e.ctx, e.credentials.Token, "child", binding, parent.ID)
	testcheck.NoError(t, err)
	if child.OperationID != "child" || child.ParentUseID != parent.ID || child.Execution != parentPlan.Execution || child.ScopeID != parentPlan.ScopeID || len(child.Objects) != 1 || child.Objects[0].Export.InstanceID != providerPlan.Execution.ID {
		t.Fatalf("child ownership was replaced by provider ownership: %+v", child)
	}
	_, err = e.bridge.Prove(e.ctx, e.credentials.Token, useProof(parentPlan, child))
	testcheck.NoError(t, err)
	testcheck.ErrorIs(t, e.bridge.ValidateUse(e.ctx, e.credentials.Token, parent), nil, "child close revoked parent")
	_, err = e.bridge.Prove(e.ctx, e.credentials.Token, executionProof(parentPlan))
	testcheck.NoError(t, err)
	attempts, err := e.store.Attempts(e.ctx)
	testcheck.NoError(t, err)
	for _, record := range attempts {
		if record.Attempt.ID == providerPlan.Execution.ID && record.ExitProven() {
			t.Fatal("parent execution released independent provider execution")
		}
	}
}

func TestParentUseProofClosesUnknownDescendantGrantWithoutClosingExecution(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "store.db"), true)
	parentPlan := e.start("parent")
	providerPlan := e.start("provider")
	_, parent := e.acquire(parentPlan, "parent-use")
	root := framehost.ExportRef{InstallationID: "provider", Release: e.plugin.Revision(), UnitID: "view", Export: "preview", Contract: e.first.Ref()}
	binding, err := e.host.PlanWith(e.ctx, e.credentials.Realm, nil, root)
	testcheck.NoError(t, err)
	child, err := e.bridge.AcquirePlan(e.ctx, e.credentials.Token, "child", binding, parent.ID)
	testcheck.NoError(t, err)
	grandchild, err := e.bridge.AcquirePlan(e.ctx, e.credentials.Token, "unknown-grandchild", binding, child.ID)
	testcheck.NoError(t, err)
	_, unrelated := e.acquire(parentPlan, "unrelated-use")
	_, err = e.bridge.Prove(e.ctx, e.credentials.Token, useProof(parentPlan, parent))
	testcheck.ErrorIs(t, err, nil, "parent actual exit could not settle the unobserved descendant")
	for _, grant := range []browser.UseGrant{parent, child, grandchild} {
		use, err := e.store.Use(e.ctx, grant.ID)
		testcheck.NoError(t, err)
		if !use.Released() {
			t.Fatalf("delegated Use remained pending: %s", grant.ID)
		}
	}
	testcheck.NoError(t, e.bridge.ValidateUse(e.ctx, e.credentials.Token, unrelated))
	attempts, err := e.store.Attempts(e.ctx)
	testcheck.NoError(t, err)
	for _, attempt := range attempts {
		if (attempt.Attempt.ID == parentPlan.Execution.ID || attempt.Attempt.ID == providerPlan.Execution.ID) && attempt.ExitProven() {
			t.Fatal("Use proof released an execution")
		}
	}
}

func TestPublicationWithdrawalPreservesAcceptedUse(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "store.db"), true)
	plan := e.start("view")
	request := browser.PublicationRequest{OperationID: "dynamic", Authority: plan.Authority, Realm: plan.Realm, Execution: plan.Execution, Object: browser.ObjectRef{ObjectID: "dynamic-object", Export: browser.LocalExport{InstanceID: plan.Execution.ID, Name: "dynamic", Contract: e.first.Ref()}}, MetadataJSON: `{"label":"dynamic"}`}
	result, err := e.bridge.Publish(e.ctx, e.credentials.Token, request)
	if err != nil || result.Decision != browser.Accepted {
		t.Fatalf("publish: %+v %v", result, err)
	}
	_, grant := e.acquire(plan, "dynamic-use")
	if len(grant.Objects) != 3 {
		t.Fatalf("dynamic Point was not captured: %+v", grant.Objects)
	}
	withdrawn, err := e.bridge.Withdraw(e.ctx, e.credentials.Token, browser.Withdrawal{Authority: plan.Authority, OperationID: result.Publication.OperationID})
	if err != nil || withdrawn.Decision != browser.Accepted {
		t.Fatalf("withdraw: %+v %v", withdrawn, err)
	}
	testcheck.ErrorIs(t, e.bridge.ValidateUse(e.ctx, e.credentials.Token, grant), nil, "withdrawal revoked an already admitted Use")
	snapshot, err := e.bridge.Snapshot(e.ctx, e.credentials.Token, snapshotRequest(e.first.Ref().Name))
	testcheck.NoError(t, err)
	if len(snapshot.Points[0].Candidates) != 1 {
		t.Fatalf("withdrawn candidate remained visible: %+v", snapshot)
	}
	testcheck.NoError(t, e.bridge.CloseSnapshot(e.ctx, e.credentials.Token, snapshot.ID))
	_, err = e.bridge.Prove(e.ctx, e.credentials.Token, useProof(plan, grant))
	testcheck.NoError(t, err)
	proof := executionProof(plan)
	proof.ScopeKind = browser.PublicationScope
	proof.PublicationOperationID = result.Publication.OperationID
	proof.CloseID = "publication-close"
	_, err = e.bridge.Prove(e.ctx, e.credentials.Token, proof)
	testcheck.NoError(t, err)
	attempts, err := e.store.Attempts(e.ctx)
	if err != nil || attempts[0].ExitProven() {
		t.Fatalf("subordinate proof released execution: %+v %v", attempts, err)
	}
}

func TestExecutionExitCoversAcceptedPublicationWithoutSeparateWithdrawal(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "store.db"), true)
	plan := e.start("view")
	request := browser.PublicationRequest{OperationID: "dynamic", Authority: plan.Authority, Realm: plan.Realm, Execution: plan.Execution, Object: browser.ObjectRef{ObjectID: "dynamic-object", Export: browser.LocalExport{InstanceID: plan.Execution.ID, Name: "dynamic", Contract: e.first.Ref()}}, MetadataJSON: `{"label":"dynamic"}`}
	publication, err := e.bridge.Publish(e.ctx, e.credentials.Token, request)
	if err != nil || publication.Decision != browser.Accepted {
		t.Fatalf("publish: %+v %v", publication, err)
	}
	_, grant := e.acquire(plan, "dynamic-use")
	if len(grant.Objects) != 3 {
		t.Fatalf("dynamic object was not retained by its original Use: %+v", grant)
	}
	leaf := executionProof(plan)
	leaf.ScopeKind = browser.PublicationScope
	leaf.PublicationOperationID = publication.Publication.OperationID
	leaf.CloseID = "publication-close"
	_, err = e.bridge.Prove(e.ctx, e.credentials.Token, leaf)
	testcheck.ErrorIs(t, err, framehost.ErrStaleBinding, "an independent publication exit bypassed Host withdrawal")
	proof := executionProof(plan)
	for range 2 {
		if acknowledgement, err := e.bridge.Prove(e.ctx, e.credentials.Token, proof); err != nil || !acknowledgement.Recorded {
			t.Fatalf("original execution exit: %+v %v", acknowledgement, err)
		}
	}
	testcheck.Error(t, e.bridge.ValidateUse(e.ctx, e.credentials.Token, grant), "execution exit left its original delegated Use active")
	attempts, err := e.store.Attempts(e.ctx)
	if err != nil || len(attempts) != 1 || !attempts[0].ExitProven() {
		t.Fatalf("execution exit was acknowledged before its attempt released: %+v %v", attempts, err)
	}
	uses, err := e.store.Uses(e.ctx)
	if err != nil || len(uses) != 1 || !uses[0].Released() {
		t.Fatalf("execution exit was acknowledged before its Use released: %+v %v", uses, err)
	}
	snapshot, err := e.bridge.Snapshot(e.ctx, e.credentials.Token, snapshotRequest(e.first.Ref().Name))
	if err != nil || len(snapshot.Points) != 1 || len(snapshot.Points[0].Candidates) != 0 {
		t.Fatalf("execution exit left its dynamic publication visible: %+v %v", snapshot, err)
	}
	testcheck.NoError(t, e.bridge.CloseSnapshot(e.ctx, e.credentials.Token, snapshot.ID))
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
	if response := call("invalid", `{"method":"poll","input":{}}`); response.Code != http.StatusUnauthorized {
		t.Fatalf("missing authentication: %d", response.Code)
	}
	if response := call(e.credentials.Token, `{"method":"poll","method":"acquire","input":{}}`); response.Code != http.StatusBadRequest {
		t.Fatalf("duplicate JSON key accepted: %d", response.Code)
	}
	if response := call(e.credentials.Token, `{"method":"poll","input":{"unknown":true}}`); response.Code != http.StatusBadRequest {
		t.Fatalf("unknown member accepted: %d", response.Code)
	}
	encoded, _ := json.Marshal(map[string]any{"method": "admitPlan", "input": plan})
	response := call(e.credentials.Token, string(encoded))
	var admission browser.PlanAdmission
	if err := json.Unmarshal(response.Body.Bytes(), &admission); err != nil || response.Code != http.StatusOK || admission.Decision != browser.PlanAdmitted || admission.Execution != plan.Execution {
		t.Fatalf("actual HTTP plan admission: %d %s", response.Code, response.Body.String())
	}
}

type recoveryFixture struct {
	Credentials browser.Credentials `json:"credentials"`
	Plan        browser.LocalPlan   `json:"plan"`
	Grant       browser.UseGrant    `json:"grant"`
}

func TestBridgeRecoveryHelper(t *testing.T) {
	path := os.Getenv("FRAME_BRIDGE_CRASH_DB")
	if path == "" {
		return
	}
	e := openBridge(t, path, false)
	plan := e.start("old")
	_, grant := e.acquire(plan, "old-unknown-ack")
	if os.Getenv("FRAME_BRIDGE_DESTROYED") == "1" {
		// The host observed its dedicated child exit, then crashed before its
		// in-memory resources could finish retiring.
		testcheck.NoError(t, e.store.MarkRealmDestroyed(e.ctx, plan.Realm))
	} else {
		publish := browser.PublicationRequest{OperationID: "old-publication", Authority: plan.Authority, Realm: plan.Realm, Execution: plan.Execution,
			Object:       browser.ObjectRef{ObjectID: "dynamic-object", Export: browser.LocalExport{InstanceID: plan.Execution.ID, Name: "dynamic", Contract: e.first.Ref()}},
			MetadataJSON: `{"label":"dynamic"}`,
		}
		if result, err := e.bridge.Publish(e.ctx, e.credentials.Token, publish); err != nil || result.Decision != browser.Accepted {
			t.Fatalf("publish before restart: %+v, %v", result, err)
		}
		if result, err := e.bridge.Withdraw(e.ctx, e.credentials.Token, browser.Withdrawal{Authority: plan.Authority, OperationID: publish.OperationID}); err != nil || result.Decision != browser.Accepted {
			t.Fatalf("withdraw before restart: %+v, %v", result, err)
		}
	}
	if err := json.NewEncoder(os.Stdout).Encode(recoveryFixture{Credentials: e.credentials, Plan: plan, Grant: grant}); err != nil {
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
	testcheck.NoError(t, json.Unmarshal(output, &fixture))
	e := openBridge(t, path, false)
	t.Cleanup(func() { _ = e.store.Close() })
	credentials, err := e.bridge.ResumeRealm(e.ctx, fixture.Credentials.Realm, fixture.Credentials.ResumeToken)
	testcheck.NoError(t, err)
	if credentials.Authority.Epoch == fixture.Credentials.Authority.Epoch {
		t.Fatal("Host epoch was reused")
	}
	reopened, err := e.bridge.OpenRealm(e.ctx, "open-test", fixture.Credentials.ResumeToken)
	if err != nil || reopened.Realm != fixture.Credentials.Realm {
		t.Fatalf("original open operation created another Realm: %+v %v", reopened, err)
	}
	leaf := executionProof(fixture.Plan)
	leaf.ScopeKind, leaf.PublicationOperationID, leaf.CloseID = browser.PublicationScope, "old-publication", "publication-close"
	for range 2 {
		if ack, err := e.bridge.Prove(e.ctx, credentials.Token, leaf); err != nil || ack.CloseID != leaf.CloseID {
			t.Fatalf("recovered original publication exit: %+v, %v", ack, err)
		}
	}
	if original, err := e.store.Attempt(e.ctx, fixture.Plan.Execution.ID); err != nil || original.ExitProven() {
		t.Fatalf("publication exit released its enclosing attempt: %+v, %v", original, err)
	}
	proof := executionProof(fixture.Plan)
	_, err = e.bridge.Prove(e.ctx, credentials.Token, proof)
	testcheck.NoError(t, err)
	result, err := e.bridge.Reconnect(e.ctx, credentials.Token, browser.ReconnectRequest{Authority: fixture.Credentials.Authority, Realm: fixture.Credentials.Realm, Executions: []browser.Execution{}})
	if err != nil || result.Mode != browser.CleanupOnly {
		t.Fatalf("recovery: %+v %v", result, err)
	}
	dependencies, err := e.store.ExecutionDependencies(e.ctx)
	if err != nil || len(dependencies) != 0 {
		t.Fatalf("original delegated protection survived confirmed exit: %+v %v", dependencies, err)
	}
	_, err = e.bridge.Acquire(e.ctx, credentials.Token, browser.AcquireRequest{OperationID: "new"})
	testcheck.ErrorIs(t, err, framehost.ErrFenced, "old Realm admitted work")
	ack, err := e.bridge.Prove(e.ctx, credentials.Token, proof)
	if err != nil || !ack.Recorded || ack.Authority != credentials.Authority {
		t.Fatalf("repeated original proof: %+v %v", ack, err)
	}
}

func TestDocumentDestructionReleasesOnlyItsOriginalRealm(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "store.db"), true)
	ordinary := e.start("shared")
	_, ordinaryUse := e.acquire(ordinary, "ordinary-use")
	credentials, document, err := e.bridge.OpenDocument(e.ctx)
	testcheck.NoError(t, err)
	owned := *e
	owned.credentials, owned.plans = credentials, nil
	local, done := owned.beginInstalledActivation("shared")
	if result, err := owned.bridge.Ready(owned.ctx, credentials.Token, owned.readyReport(local)); err != nil || result.Decision != browser.Accepted {
		t.Fatalf("document ready: %+v %v", result, err)
	}
	testcheck.NoError(t, <-done)
	_, localUse := owned.acquire(local, "local-use")
	testcheck.NoError(t, e.bridge.SealRealm(e.ctx, credentials.Token))
	assertRetained := func(expected map[string]framehost.RealmID) {
		t.Helper()
		obligations, err := e.bridge.Retained(e.ctx)
		if err != nil || len(obligations) != len(expected) {
			t.Fatalf("outstanding obligations: %+v, %v", obligations, err)
		}
		for _, obligation := range obligations {
			id := obligation.UseID
			if id == "" {
				id = obligation.ExecutionID
			}
			if expected[id] != obligation.Realm || len(obligation.Releases) != 1 || obligation.Releases[0].InstallationID != "shared" || obligation.Releases[0].Release != e.plugin.Revision() {
				t.Fatalf("unexpected retained obligation: %+v", obligation)
			}
			delete(expected, id)
		}
	}
	assertRetained(map[string]framehost.RealmID{local.Execution.ID: local.Realm, localUse.ID: local.Realm, ordinary.Execution.ID: ordinary.Realm, ordinaryUse.ID: ordinary.Realm})
	for range 2 {
		testcheck.NoError(t, document.Destroyed(e.ctx))
	}
	_, err = e.bridge.ResumeRealm(e.ctx, credentials.Realm, credentials.ResumeToken)
	testcheck.ErrorIs(t, err, framehost.ErrFenced, "destroyed document resumed")
	assertRetained(map[string]framehost.RealmID{ordinary.Execution.ID: ordinary.Realm, ordinaryUse.ID: ordinary.Realm})
	testcheck.ErrorIs(t, e.bridge.ValidateUse(e.ctx, e.credentials.Token, ordinaryUse), nil, "same installation lost its independent live Use")
	testcheck.NoError(t, e.host.WaitInstanceRetired(e.ctx, local.Execution.ID))
	record, err := e.store.Attempt(e.ctx, local.Execution.ID)
	if err != nil || !record.ExitProven() || record.Proof.Kind != "browser-document-destroyed" {
		t.Fatalf("wrong original proof: %+v %v", record, err)
	}
	var witnessed framehost.RealmID
	if err := json.Unmarshal(record.Proof.Evidence, &witnessed); err != nil || witnessed != local.Realm {
		t.Fatalf("wrong document generation: %+v %v", witnessed, err)
	}
}

func TestDocumentDestructionLeavesRecoveryForOtherRealms(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "store.db"), true)
	credentials, earlier, err := e.bridge.OpenDocument(e.ctx)
	testcheck.NoError(t, err)
	previous := *e
	previous.credentials = credentials
	plan := previous.start("previous-document")
	_, use := previous.acquire(plan, "previous-use")
	defer func() { testcheck.Check(t, earlier.Destroyed(e.ctx)) }()
	// The original caller recorded its witness and lost the rest of its work.
	testcheck.NoError(t, e.store.MarkRealmDestroyed(e.ctx, plan.Realm))

	_, current, err := e.bridge.OpenDocument(e.ctx)
	testcheck.NoError(t, err)
	testcheck.NoError(t, current.Destroyed(e.ctx))
	attempt, err := e.store.Attempt(e.ctx, plan.Execution.ID)
	testcheck.NoError(t, err)
	approval, err := e.store.Use(e.ctx, use.ID)
	testcheck.NoError(t, err)
	if attempt.ExitProven() || approval.Released() {
		t.Error("the unrelated document acknowledged an execution or Use belonging to an earlier witness")
	}
}

func TestReconstructionSettlesWitnessedDestruction(t *testing.T) {
	path := filepath.Join(t.TempDir(), "store.db")
	command := exec.Command(os.Args[0], "-test.run=^TestBridgeRecoveryHelper$")
	command.Env = append(os.Environ(), "FRAME_BRIDGE_CRASH_DB="+path, "FRAME_BRIDGE_DESTROYED=1")
	output, err := command.Output()
	if err != nil {
		t.Fatalf("original host: %v %s", err, output)
	}
	var original recoveryFixture
	testcheck.NoError(t, json.Unmarshal(output, &original))

	e := openBridge(t, path, true)
	_, err = e.bridge.OpenRealm(e.ctx, "open-test", original.Credentials.ResumeToken)
	testcheck.ErrorIs(t, err, framehost.ErrFenced, "replayed original opening of a destroyed Realm")
	outstanding, err := e.bridge.Retained(e.ctx)
	if err != nil || len(outstanding) != 0 {
		t.Fatalf("retained after reconstructing a destroyed document: %+v %v", outstanding, err)
	}
	attempt, err := e.store.Attempt(e.ctx, original.Plan.Execution.ID)
	if err != nil || !attempt.ExitProven() || attempt.Proof.Kind != "browser-document-destroyed" {
		t.Fatalf("reconstructed original execution: %+v %v", attempt, err)
	}
	uses, err := e.store.ExecutionUses(e.ctx, original.Plan.Execution.ID)
	if err != nil || len(uses) != 1 || uses[0].Approval.ID != original.Grant.ID || !uses[0].Released() {
		t.Fatalf("reconstructed original Use: %+v %v", uses, err)
	}
}

func TestBridgeRequiresSQLiteHostAuthority(t *testing.T) {
	host, err := framehost.New(t.Context(), framehost.Config{})
	testcheck.NoError(t, err)
	defer host.Close(t.Context())
	_, err = browser.NewBridge(t.Context(), browser.BridgeConfig{Host: host, Source: testModules{}})
	testcheck.ErrorIs(t, err, frame.ErrInvalid, "volatile host opened a browser bridge")
}

func TestStoreHandleReplacementCannotRetargetTheHostAuthority(t *testing.T) {
	gate := framehost.NewAdmission()
	original, err := sqlite.Open(t.Context(), sqlite.Config{Path: filepath.Join(t.TempDir(), "original.db"), Admission: gate})
	testcheck.NoError(t, err)
	copied := original
	defer copied.Close()
	replacement, err := sqlite.Open(t.Context(), sqlite.Config{Path: filepath.Join(t.TempDir(), "replacement.db"), Admission: gate})
	testcheck.NoError(t, err)
	defer replacement.Close()
	host, err := framehost.New(t.Context(), framehost.Config{Authority: &original})
	testcheck.NoError(t, err)
	defer host.Close(t.Context())
	original = replacement
	bridge, err := browser.NewBridge(t.Context(), browser.BridgeConfig{Host: host, Source: testModules{}})
	testcheck.NoError(t, err)
	credentials, err := bridge.OpenRealm(t.Context(), "open-original", "0123456789abcdef0123456789abcdef")
	testcheck.NoError(t, err)
	defer bridge.SealRealm(t.Context(), credentials.Token)
	if credential, err := copied.RealmOperation(t.Context(), "open-original"); err != nil || credential.ID != credentials.Realm {
		t.Fatalf("original driver lost its database: %+v, %v", credential, err)
	}
	_, err = replacement.RealmOperation(t.Context(), "open-original")
	testcheck.ErrorIs(t, err, sql.ErrNoRows, "original driver wrote to the replacement database")
}

func TestBridgeRejectsUnusablePointConfiguration(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "state.sqlite"), true)
	service, err := framehost.NewContract[string]("test.service", "1")
	testcheck.NoError(t, err)
	otherVersion, err := framehost.NewPoint[testMetadata, browser.Object](e.first.Ref().Name, "2")
	testcheck.NoError(t, err)
	for _, test := range []struct {
		name   string
		points []framehost.ContractRef
	}{
		{name: "invalid reference", points: []framehost.ContractRef{{}}},
		{name: "service contract", points: []framehost.ContractRef{service.Ref()}},
		{name: "duplicate point", points: []framehost.ContractRef{e.first.Ref(), e.first.Ref()}},
		{name: "ambiguous versions", points: []framehost.ContractRef{e.first.Ref(), otherVersion.Ref()}},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, err := browser.NewBridge(t.Context(), browser.BridgeConfig{Host: e.host, Source: testModules{}, Points: test.points})
			testcheck.ErrorIs(t, err, frame.ErrInvalid, "unusable point configuration was admitted")
		})
	}
	for _, points := range [][]framehost.ContractRef{nil, {e.first.Ref(), e.second.Ref()}} {
		_, err := browser.NewBridge(t.Context(), browser.BridgeConfig{Host: e.host, Source: testModules{}, Points: points})
		testcheck.ErrorIs(t, err, nil, "valid point configuration was refused")
	}
}

func TestWaitingPollHoldsAnObservedProjectionUntilItGainsAPlanOrFence(t *testing.T) {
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
	_, err = e.bridge.Ready(e.ctx, credentials.Token, e.readyReport(plan))
	testcheck.NoError(t, err)
	testcheck.NoError(t, <-activated)
	e.plans = append(e.plans, plan)
	fences := next(observed.poll)
	testcheck.NoError(t, e.bridge.SealRealm(e.ctx, credentials.Token))
	observed = <-fences
	if observed.err != nil {
		t.Fatal(observed.err)
	}

	if len(observed.poll.Fences) != 1 || observed.poll.Fences[0] != plan.ScopeRef {
		t.Fatalf("lost original fence: %+v", observed.poll)
	}
	held(observed.poll)
}

func TestControlHTTPRejectsInvalidShapeBeforeDispatch(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "state.sqlite"), true)
	credentials, err := e.bridge.OpenRealm(e.ctx, "http-shape", "0123456789abcdef0123456789abcdef")
	testcheck.NoError(t, err)
	e.credentials = credentials
	authority, err := json.Marshal(credentials.Authority)
	testcheck.NoError(t, err)
	realm, err := json.Marshal(credentials.Realm)
	testcheck.NoError(t, err)
	reconnect := `{"authority":` + string(authority) + `,"realm":` + string(realm)
	proof := `{"closeId":"close","authority":` + string(authority) + `,"realm":` + string(realm) + `,"execution":{"id":"unavailable","generation":"1"},"scopeId":"scope","scopeGeneration":"1","scopeKind":"invented","instances":[],"status":"released"}`
	cases := []struct {
		name string
		body string
	}{
		{"null envelope", `null`},
		{"missing method", `{"input":{}}`},
		{"null method", `{"method":null,"input":{}}`},
		{"wrong method type", `{"method":1,"input":{}}`},
		{"missing input", `{"method":"poll"}`},
		{"unknown envelope field", `{"method":"poll","input":{},"extra":true}`},
		{"null poll", `{"method":"poll","input":null}`},
		{"wrong poll type", `{"method":"poll","input":[]}`},
		{"unknown poll field", `{"method":"poll","input":{"extra":true}}`},
		{"missing executions", `{"method":"reconnect","input":` + reconnect + `}}`},
		{"null executions", `{"method":"reconnect","input":` + reconnect + `,"executions":null}}`},
		{"wrong executions type", `{"method":"reconnect","input":` + reconnect + `,"executions":{}}}`},
		{"null execution", `{"method":"reconnect","input":` + reconnect + `,"executions":[null]}}`},
		{"missing authority epoch", `{"method":"reconnect","input":{"authority":{"id":"` + credentials.Authority.ID + `"},"realm":` + string(realm) + `,"executions":[]}}`},
		{"unknown proof scope", `{"method":"prove","input":` + proof + `}`},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodPost, "/control", bytes.NewBufferString(test.body))
			request.Header.Set("Authorization", "Bearer "+credentials.Token)
			response := httptest.NewRecorder()
			e.bridge.Handler().ServeHTTP(response, request)
			var problem browser.HTTPProblem
			testcheck.NoError(t, json.Unmarshal(response.Body.Bytes(), &problem))
			if response.Code != http.StatusBadRequest || problem.Code != "invalid_plan" {
				t.Fatalf("invalid request admitted: status=%d body=%s", response.Code, response.Body.String())
			}
		})
	}
	request := browser.ReconnectRequest{Authority: credentials.Authority, Realm: credentials.Realm, Executions: []browser.Execution{}}
	response := controlReply(t, e.bridge, credentials.Token, "reconnect", request)
	var result browser.ReconnectResult
	testcheck.NoError(t, json.Unmarshal(response.Body.Bytes(), &result))
	if response.Code != http.StatusOK || result.Mode != browser.Revalidated || len(result.Executions) != 0 {
		t.Fatalf("malformed requests sealed the original Realm: status=%d body=%s", response.Code, response.Body.String())
	}
	if response := controlReply(t, e.bridge, credentials.Token, "poll", browser.PollRequest{}); response.Code != http.StatusOK {
		t.Fatalf("valid empty input refused: status=%d body=%s", response.Code, response.Body.String())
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

func TestControlResponsesMatchGeneratedSDK(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "state.sqlite"), true)
	var samples []struct {
		Method string          `json:"method"`
		Body   json.RawMessage `json:"body"`
	}
	capture := func(method string, input any) json.RawMessage {
		t.Helper()
		response := controlReply(t, e.bridge, e.credentials.Token, method, input)
		if response.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", method, response.Code, response.Body.String())
		}
		sample := struct {
			Method string          `json:"method"`
			Body   json.RawMessage `json:"body"`
		}{Method: method, Body: bytes.Clone(response.Body.Bytes())}
		samples = append(samples, sample)
		return sample.Body
	}
	plan, activated := e.beginActivation("component")
	capture("poll", browser.PollRequest{})
	capture("admitPlan", plan)
	capture("ready", e.readyReport(plan))
	testcheck.NoError(t, <-activated)
	capture("poll", browser.PollRequest{})
	var snapshot browser.Snapshot
	testcheck.NoError(t, json.Unmarshal(capture("snapshot", snapshotRequest(e.first.Ref().Name)), &snapshot))
	capture("closeSnapshot", snapshot.ID)
	request := e.selectionRequest(plan, "acquire")
	var grant browser.UseGrant
	testcheck.NoError(t, json.Unmarshal(capture("acquire", request), &grant))
	capture("validateUse", grant)
	publicationRequest := browser.PublicationRequest{OperationID: "dynamic", Authority: plan.Authority, Realm: plan.Realm, Execution: plan.Execution, Object: browser.ObjectRef{ObjectID: "dynamic-object", Export: browser.LocalExport{InstanceID: plan.Execution.ID, Name: "dynamic", Contract: e.first.Ref()}}, MetadataJSON: `{"label":"dynamic"}`}
	var publication browser.PublicationResult
	testcheck.NoError(t, json.Unmarshal(capture("publish", publicationRequest), &publication))
	capture("publication", publicationRequest.OperationID)
	capture("withdraw", browser.Withdrawal{Authority: plan.Authority, OperationID: publication.Publication.OperationID})
	capture("prove", useProof(plan, grant))
	capture("reconnect", browser.ReconnectRequest{Authority: plan.Authority, Realm: plan.Realm, Executions: []browser.Execution{plan.Execution}})

	var err error
	e.plugin, err = framehost.Define(framehost.Definition{Revision: value.Hash([]byte("no-export-unit")), Units: []framehost.Unit{{Declaration: framehost.UnitDeclaration{ID: "view", Profile: framehost.BrowserJS}}}})
	testcheck.NoError(t, err)
	plan, activated = e.pendingUnit("no-exports")
	var received browser.Poll
	testcheck.NoError(t, json.Unmarshal(capture("poll", browser.PollRequest{}), &received))
	if len(received.Plans) != 1 || received.Plans[0].Execution != plan.Execution {
		t.Fatalf("missing pending plan for unit without exports: %+v", received)
	}
	plan = received.Plans[0]
	e.admit(plan)
	capture("admitPlan", plan)
	capture("ready", e.readyReport(plan))
	testcheck.NoError(t, <-activated)

	var generated bytes.Buffer
	testcheck.NoError(t, browser.WriteControlProtocol(io.Discard, &generated))
	module := filepath.Join(t.TempDir(), "protocol.generated.ts")
	testcheck.NoError(t, os.WriteFile(module, generated.Bytes(), 0600))
	input, err := json.Marshal(samples)
	testcheck.NoError(t, err)
	command := exec.CommandContext(t.Context(), "node", "--input-type=module", "-e", `
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { pathToFileURL } from "node:url";
const { decodeControlOutput } = await import(pathToFileURL(process.argv[1]));
for (const { method, body } of JSON.parse(readFileSync(0, "utf8")))
  assert.doesNotThrow(() => decodeControlOutput(method, body), method + ": " + JSON.stringify(body));
`, module)
	command.Stdin = bytes.NewReader(input)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("actual Handler replies failed SDK admission: %s\n%v", output, err)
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
