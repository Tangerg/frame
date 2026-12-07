package browser_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go"
	"github.com/Tangerg/frame/sdk/go/browser"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	"github.com/Tangerg/frame/sdk/go/sqlite"
	"github.com/Tangerg/frame/sdk/go/value"
)

type childRecoveryProvider struct {
	Plan  browser.LocalPlan `json:"plan"`
	Grant browser.UseGrant  `json:"grant"`
}

type childRecoveryFixture struct {
	Parent    recoveryFixture         `json:"parent"`
	Providers []childRecoveryProvider `json:"providers"`
	Unrelated childRecoveryProvider   `json:"unrelated"`
}

func TestBridgeChildRecoveryHelper(t *testing.T) {
	path := os.Getenv("FRAME_BRIDGE_CHILD_CRASH_DB")
	if path == "" {
		return
	}
	e := openBridge(t, path, false)
	parentPlan := e.start("parent")
	_, parent := e.acquire(parentPlan, "parent-use")
	fixture := childRecoveryFixture{Parent: recoveryFixture{Credentials: e.credentials, Plan: parentPlan, Grant: parent}}
	for _, id := range []string{"provider-a", "provider-b"} {
		plan := e.start(id)
		root := framehost.ExportRef{InstallationID: framehost.InstallationID(id), Release: e.plugin.Revision(), UnitID: "view", Export: "preview", Contract: e.first.Ref()}
		binding, err := e.host.PlanWith(e.ctx, e.credentials.Realm.HostRealm(), nil, root)
		testcheck.NoError(t, err)
		child, err := e.bridge.AcquirePlan(e.ctx, e.credentials.Token, "child:"+id, binding, parent.ID)
		testcheck.NoError(t, err)
		fixture.Providers = append(fixture.Providers, childRecoveryProvider{Plan: plan, Grant: child})
	}
	otherPlan := e.start("unrelated")
	_, other := e.acquire(otherPlan, "unrelated-use")
	fixture.Unrelated = childRecoveryProvider{Plan: otherPlan, Grant: other}
	testcheck.NoError(t, json.NewEncoder(os.Stdout).Encode(fixture))
	// The parent kills the actual process after it receives the durable grants.
	// No Host, Store, Use or execution cleanup runs before the crash.
	_, _ = io.Copy(io.Discard, os.Stdin)
	t.Fatal("parent ended helper input instead of killing the original Host")
}

func crashBridgeWithChildren(t *testing.T, path string) childRecoveryFixture {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestBridgeChildRecoveryHelper$")
	command.Env = append(os.Environ(), "FRAME_BRIDGE_CHILD_CRASH_DB="+path)
	var stderr bytes.Buffer
	command.Stderr = &stderr
	input, err := command.StdinPipe()
	testcheck.NoError(t, err)
	defer input.Close()
	output, err := command.StdoutPipe()
	testcheck.NoError(t, err)
	testcheck.NoError(t, command.Start())
	stopped := false
	defer func() {
		if !stopped {
			_ = command.Process.Kill()
			_ = command.Wait()
		}
	}()
	var fixture childRecoveryFixture
	if err := json.NewDecoder(output).Decode(&fixture); err != nil {
		_ = command.Process.Kill()
		_ = command.Wait()
		stopped = true
		t.Fatalf("receive original child grants: %v\n%s", err, stderr.String())
	}
	testcheck.NoError(t, command.Process.Kill())
	err = command.Wait()
	stopped = true
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.Success() {
		t.Fatalf("original Host did not terminate abruptly: %v\n%s", err, stderr.String())
	}
	return fixture
}

func TestChildDependencyOutsideStartAttemptSurvivesHostProcessCrash(t *testing.T) {
	path := filepath.Join(t.TempDir(), "store.db")
	fixture := crashBridgeWithChildren(t, path)
	e := openBridge(t, path, false)
	t.Cleanup(func() { testcheck.Check(t, e.store.Close()) })
	_, err := e.store.RecoverInstallations(e.ctx)
	testcheck.NoError(t, err)
	testcheck.NoError(t, e.host.Restore(e.ctx, []*framehost.Plugin{e.plugin}))
	testcheck.Equal(t, len(e.host.Observations()), 0, "restoration created new executions for surviving browser objects")
	attempts, err := e.store.Attempts(e.ctx)
	if err != nil || len(attempts) != 4 {
		t.Fatalf("original execution attempts: %+v %v", attempts, err)
	}
	for _, record := range attempts {
		if record.Attempt.ID == fixture.Parent.Plan.Execution.ID {
			dependencies := record.Attempt.Binding().Dependencies()
			if len(dependencies) != 1 || dependencies[0].InstallationID != "parent" {
				t.Fatalf("fixture already included child providers in StartAttempt: %+v", dependencies)
			}
		}
	}
	readUses := func() map[string]sqlite.UseRecord {
		t.Helper()
		uses, err := e.store.Uses(e.ctx)
		if err != nil || len(uses) != 4 {
			t.Fatalf("original durable uses: %+v %v", uses, err)
		}
		result := make(map[string]sqlite.UseRecord, len(uses))
		for _, use := range uses {
			result[use.Approval.ID] = use
		}
		return result
	}
	uses := readUses()
	for _, provider := range fixture.Providers {
		child, exists := uses[provider.Grant.ID]
		if !exists || child.Released() || child.Approval.ParentID != fixture.Parent.Grant.ID || child.Approval.ExecutionID != fixture.Parent.Plan.Execution.ID {
			t.Fatalf("crash lost the original delegated child owner: %+v", child)
		}
		dependencies := child.Approval.Binding.Dependencies()
		if len(dependencies) != 1 || dependencies[0].InstallationID != provider.Plan.Unit.Source.InstallationID || dependencies[0].Release != e.plugin.Revision() {
			t.Fatalf("child did not retain its additional exact provider: %+v", dependencies)
		}
	}
	assertDependencies := func(expected ...framehost.InstallationID) {
		t.Helper()
		dependencies, err := e.store.ExecutionDependencies(e.ctx)
		testcheck.NoError(t, err)
		actual := make([]framehost.InstallationID, 0, len(dependencies))
		for _, dependency := range dependencies {
			if dependency.Release != e.plugin.Revision() {
				t.Fatalf("retained provider release changed: %+v", dependency)
			}
			actual = append(actual, dependency.InstallationID)
		}
		slices.Sort(actual)
		slices.Sort(expected)
		if !slices.Equal(actual, expected) {
			t.Fatalf("exact surviving dependency range: got %v, want %v", actual, expected)
		}
	}
	assertDependencies("parent", "provider-a", "provider-b", "unrelated")
	credentials, err := e.bridge.ResumeRealm(e.ctx, fixture.Parent.Credentials.Realm, fixture.Parent.Credentials.ResumeToken)
	testcheck.NoError(t, err)
	result, err := e.bridge.Reconnect(e.ctx, credentials.Token, browser.ReconnectRequest{Authority: fixture.Parent.Credentials.Authority, Realm: credentials.Realm, Executions: []browser.Execution{fixture.Parent.Plan.Execution}})
	if err != nil || result.Mode != browser.CleanupOnly || credentials.Authority.Epoch == fixture.Parent.Credentials.Authority.Epoch {
		t.Fatalf("old Realm did not enter cleanup-only in the new epoch: %+v %v", result, err)
	}
	_, err = e.bridge.Acquire(e.ctx, credentials.Token, browser.AcquireRequest{OperationID: "after-crash", ParentUseID: fixture.Parent.Grant.ID})
	testcheck.ErrorIs(t, err, framehost.ErrFenced, "old parent admitted new work after reconstruction")
	replacement, err := framehost.Define(framehost.Definition{Revision: value.Hash([]byte("replacement-browser-plugin")), Units: []framehost.Unit{{Declaration: e.plugin.Units()[0]}}})
	testcheck.NoError(t, err)
	testcheck.ErrorIs(t, e.host.Replace(e.ctx, "provider-a", replacement, nil), framehost.ErrRecoveryRequired, "replacement crossed unresolved original child protection")
	prove := func(proof browser.CloseProof) {
		t.Helper()
		ack, err := e.bridge.Prove(e.ctx, credentials.Token, proof)
		if err != nil || !ack.Recorded {
			t.Fatalf("original exit was not durably acknowledged: %+v %v", ack, err)
		}
	}
	first := fixture.Providers[0]
	second := fixture.Providers[1]
	wrong := useProof(fixture.Parent.Plan, first.Grant)
	wrong.UseID = second.Grant.ID
	_, err = e.bridge.Prove(e.ctx, credentials.Token, wrong)
	testcheck.ErrorIs(t, err, framehost.ErrStaleBinding, "another child's object range released the original child")
	prove(useProof(fixture.Parent.Plan, first.Grant))
	uses = readUses()
	if !uses[first.Grant.ID].Released() || uses[second.Grant.ID].Released() || uses[fixture.Parent.Grant.ID].Released() || uses[fixture.Unrelated.Grant.ID].Released() {
		t.Fatalf("child proof released another owner: %+v", uses)
	}
	prove(executionProof(first.Plan))
	assertDependencies("parent", "provider-b", "unrelated")
	parentProof := useProof(fixture.Parent.Plan, fixture.Parent.Grant)
	prove(parentProof)
	prove(parentProof) // Lost acknowledgement reuses the same original evidence.
	uses = readUses()
	if !uses[fixture.Parent.Grant.ID].Released() || !uses[second.Grant.ID].Released() || uses[fixture.Unrelated.Grant.ID].Released() {
		t.Fatalf("parent proof failed to settle exactly its delegated closure: %+v", uses)
	}
	attempts, err = e.store.Attempts(e.ctx)
	testcheck.NoError(t, err)
	for _, record := range attempts {
		if record.Attempt.ID != first.Plan.Execution.ID && record.ExitProven() {
			t.Fatalf("a subordinate Use proof released an independent execution: %+v", record)
		}
	}
	prove(executionProof(second.Plan))
	prove(executionProof(fixture.Parent.Plan))
	assertDependencies("unrelated")
	testcheck.ErrorIs(t, e.host.Replace(e.ctx, "provider-a", replacement, nil), framehost.ErrRecoveryRequired, "partial cleanup reopened global recovery before all owners settled")
	prove(executionProof(fixture.Unrelated.Plan))
	assertDependencies()
	testcheck.NoError(t, e.host.Admission().Recover(e.ctx, func(ctx context.Context) error {
		dependencies, err := e.store.ExecutionDependencies(ctx)
		if err != nil {
			return err
		}
		if len(dependencies) != 0 {
			return framehost.ErrRecoveryRequired
		}
		return nil
	}))
	testcheck.ErrorIs(t, e.host.Replace(e.ctx, "provider-a", replacement, nil), nil, "confirmed original exits did not unblock replacement")
	if outcome, err := e.host.Close(e.ctx); err != nil || !outcome.Released {
		t.Fatalf("close reconstructed Host: %+v %v", outcome, err)
	}
}

func TestFailedExecutionProofRemainsInCompletePoll(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.sqlite")
	e := openBridge(t, path, true)
	plan := e.start("component")
	before, err := e.bridge.Poll(e.ctx, e.credentials.Token, browser.PollRequest{})
	if err != nil || len(before.Fences) != 0 {
		t.Fatalf("ready execution was already fenced: %+v %v", before, err)
	}
	fault, err := sql.Open("sqlite", path)
	testcheck.NoError(t, err)
	t.Cleanup(func() {
		if _, err := fault.Exec(`DROP TRIGGER IF EXISTS refuse_release`); err != nil {
			t.Error(err)
		}
		testcheck.Check(t, fault.Close())
	})
	if _, err := fault.Exec(`CREATE TRIGGER refuse_release BEFORE UPDATE OF proof ON frame_attempts BEGIN SELECT RAISE(ABORT, 'injected release failure'); END`); err != nil {
		t.Fatal(err)
	}
	proof := executionProof(plan)
	_, err = e.bridge.Prove(e.ctx, e.credentials.Token, proof)
	testcheck.Error(t, err, "fault did not reach durable release")
	for range 2 {
		pending, err := e.bridge.Poll(e.ctx, e.credentials.Token, browser.PollRequest{})
		if err != nil || len(pending.Plans) != 0 || len(pending.Fences) != 1 || pending.Fences[0].ScopeID != plan.ScopeID || pending.Fences[0].ScopeGeneration != plan.ScopeGeneration {
			t.Fatalf("unsettled exit disappeared from complete projection: %+v %v", pending, err)
		}
	}
	_, err = fault.Exec(`DROP TRIGGER refuse_release`)
	testcheck.NoError(t, err)
	ack, err := e.bridge.Prove(e.ctx, e.credentials.Token, proof)
	if err != nil || !ack.Recorded {
		t.Fatalf("original proof did not settle: %+v %v", ack, err)
	}
	pending, err := e.bridge.Poll(e.ctx, e.credentials.Token, browser.PollRequest{})
	if err != nil || len(pending.Plans) != 0 || len(pending.Fences) != 0 {
		t.Fatalf("settled execution remained pending: %+v %v", pending, err)
	}
}

type interruptedPublicationMetadata string

var errPublicationCodec = errors.New("publication metadata interrupted")

func (m interruptedPublicationMetadata) MarshalJSON() ([]byte, error) { return json.Marshal(string(m)) }
func (interruptedPublicationMetadata) JSONSchemaModel() any           { return "" }
func (m *interruptedPublicationMetadata) UnmarshalJSON(raw []byte) error {
	var decoded string
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return err
	}
	switch decoded {
	case "panic":
		panic(errPublicationCodec)
	}
	*m = interruptedPublicationMetadata(decoded)
	return nil
}

func TestPublicationInterruptionRetainsOriginalFailure(t *testing.T) {
	point, err := framehost.NewPoint[interruptedPublicationMetadata, browser.Object]("test.interrupted-publication", "1")
	testcheck.NoError(t, err)
	e := openBridge(t, filepath.Join(t.TempDir(), "state.db"), true)
	testcheck.NoError(t, e.host.Register(point))
	e.plugin, err = framehost.Define(framehost.Definition{Revision: value.Hash([]byte("interrupted-publication")), Units: []framehost.Unit{{Declaration: framehost.UnitDeclaration{ID: "view", Profile: framehost.BrowserJS, Exports: []framehost.ExportDeclaration{{Name: "preview", Contract: e.first.Ref()}, {Name: "theme", Contract: e.second.Ref()}, {Name: "interrupted", Contract: point.Ref()}}}}}})
	testcheck.NoError(t, err)
	plan, activated := e.beginActivation("publisher")
	report := e.readyReport(plan)
	for i := range report.Objects {
		if report.Objects[i].Object.Export.Contract == point.Ref() {
			report.Objects[i].MetadataJSON = `"safe"`
		}
	}
	if result, err := e.bridge.Ready(e.ctx, e.credentials.Token, report); err != nil || result.Decision != browser.Accepted {
		t.Fatalf("Ready: %+v %v", result, err)
	}
	testcheck.NoError(t, <-activated)
	request := browser.PublicationRequest{OperationID: "interrupted", Authority: plan.Authority, Realm: plan.Realm, Execution: plan.Execution, Object: browser.ObjectRef{ObjectID: "dynamic-object", Export: browser.LocalExport{InstanceID: plan.Execution.ID, Name: "dynamic", Contract: point.Ref()}}, MetadataJSON: `"panic"`}
	done := make(chan struct{})
	var returned bool
	var panicked any
	go func() {
		defer close(done)
		defer func() { panicked = recover() }()
		_, _ = e.bridge.Publish(e.ctx, e.credentials.Token, request)
		returned = true
	}()
	testcheck.Await(t, e.ctx, done, "done")
	if returned || panicked != errPublicationCodec {
		t.Fatalf("unexpected interruption: returned=%v panic=%v", returned, panicked)
	}
	for range 2 {
		observed, err := e.bridge.Publication(e.ctx, e.credentials.Token, request.OperationID)
		if !errors.Is(err, framehost.ErrUnavailable) || observed.Publication != nil {
			t.Fatalf("interrupted publication appeared successful: %+v, %v", observed, err)
		}
	}
	replayed, err := e.bridge.Publish(e.ctx, e.credentials.Token, request)
	if !errors.Is(err, framehost.ErrUnavailable) || replayed.Publication != nil {
		t.Fatalf("interrupted publication replayed as success: %+v, %v", replayed, err)
	}
	changed := request
	changed.MetadataJSON = `"safe"`
	_, err = e.bridge.Publish(e.ctx, e.credentials.Token, changed)
	testcheck.ErrorIs(t, err, sqlite.ErrConflict, "interrupted operation admitted another request")
	_, err = e.host.Publication(plan.Execution.ID, request.OperationID)
	testcheck.ErrorIs(t, err, framehost.ErrUnavailable, "interrupted operation published")
	_, err = e.store.RealmReceipt(e.ctx, request.OperationID)
	testcheck.ErrorIs(t, err, nil, "receipt not archived")
}

func TestResumedRealmPreservesItsExactBoundedIdentity(t *testing.T) {
	for _, test := range []struct {
		name  string
		realm browser.Realm
	}{
		{"punctuation in id", browser.Realm{ID: "realm.with.dots", Epoch: "epoch"}},
		{"punctuation in epoch", browser.Realm{ID: "realm", Epoch: "epoch.with.dots"}},
		{"bounded components", browser.Realm{ID: strings.Repeat("a", frame.MaxNameBytes), Epoch: strings.Repeat("b", frame.MaxNameBytes)}},
		{"unicode", browser.Realm{ID: "窗口.原始", Epoch: "纪元:一"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			e := openBridge(t, filepath.Join(t.TempDir(), "state.sqlite"), true)
			const resumeToken = "0123456789abcdef0123456789abcdef"
			_, err := e.store.RegisterRealm(e.ctx, sqlite.RealmCredential{ID: test.realm.ID, Epoch: test.realm.Epoch, OperationID: "original-realm", ResumeVerifier: value.Hash([]byte(resumeToken))})
			testcheck.NoError(t, err)
			credentials, err := e.bridge.ResumeRealm(e.ctx, test.realm, resumeToken)
			testcheck.NoError(t, err)
			projection, err := e.bridge.Poll(e.ctx, credentials.Token, browser.PollRequest{})
			if err != nil || projection.Realm != test.realm {
				t.Fatalf("resumed credential lost its Realm: %+v, %v", projection.Realm, err)
			}
			testcheck.ErrorIs(t, test.realm.HostRealm().Validate(), nil, "valid Realm components produced an invalid Frame identity")
		})
	}
}

func TestRealmComponentsCannotAliasAnotherRealmsExecutionProof(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "state.sqlite"), true)
	original := browser.Realm{ID: "realm:epoch", Epoch: "generation"}
	foreign := browser.Realm{ID: "realm", Epoch: "epoch:generation"}
	const resumeToken = "0123456789abcdef0123456789abcdef"
	_, err := e.store.RegisterRealm(e.ctx, sqlite.RealmCredential{ID: foreign.ID, Epoch: foreign.Epoch, OperationID: "foreign-realm", ResumeVerifier: value.Hash([]byte(resumeToken))})
	testcheck.NoError(t, err)
	credentials, err := e.bridge.ResumeRealm(e.ctx, foreign, resumeToken)
	testcheck.NoError(t, err)
	source := framehost.UnitRef{InstallationID: "provider", Release: value.Hash([]byte("provider")), UnitID: "view"}
	attempt := framehost.Attempt{
		ID: "original-execution", Epoch: e.store.Epoch(), Source: source,
		Units: []framehost.UnitBinding{{Source: source, Configuration: value.Hash(nil)}},
		Realm: string(original.HostRealm()), Profile: framehost.BrowserJS, Scope: "original-scope", ScopeGeneration: 1, Generation: 1,
	}
	_, err = e.store.RecordAttempt(e.ctx, attempt)
	testcheck.NoError(t, err)
	proof := browser.CloseProof{
		CloseID: "foreign-close", Authority: credentials.Authority, Realm: foreign,
		Execution: browser.Execution{ID: attempt.ID, Generation: "1"}, ScopeID: string(attempt.Scope), ScopeGeneration: "1",
		ScopeKind: browser.ExecutionScope, Instances: []string{attempt.ID}, Status: frame.ResourceReleased,
	}
	if ack, err := e.bridge.Prove(e.ctx, credentials.Token, proof); !errors.Is(err, framehost.ErrStaleBinding) || ack.Recorded {
		t.Fatalf("another Realm settled the original execution: %+v, %v", ack, err)
	}
	if record, err := e.store.Attempt(e.ctx, attempt.ID); err != nil || record.State() != framehost.AttemptApproved {
		t.Fatalf("foreign proof changed original protection: %+v, %v", record, err)
	}
	_, err = e.store.RegisterRealm(e.ctx, sqlite.RealmCredential{ID: original.ID, Epoch: original.Epoch, OperationID: "original-realm", ResumeVerifier: value.Hash([]byte(resumeToken))})
	testcheck.NoError(t, err)
	owner, err := e.bridge.ResumeRealm(e.ctx, original, resumeToken)
	testcheck.NoError(t, err)
	proof.Realm, proof.CloseID = original, "original-close"
	if ack, err := e.bridge.Prove(e.ctx, owner.Token, proof); err != nil || !ack.Recorded {
		t.Fatalf("original Realm cannot settle its execution: %+v, %v", ack, err)
	}
}

func TestResumeRealmPreservesCredentialReadFailures(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "state.sqlite"), false)
	t.Cleanup(func() { _ = e.store.Close() })
	credentials, err := e.bridge.OpenRealm(e.ctx, "realm", "0123456789abcdef0123456789abcdef")
	testcheck.NoError(t, err)
	for _, realm := range []browser.Realm{credentials.Realm, {ID: "missing", Epoch: "missing"}} {
		_, err := e.bridge.ResumeRealm(e.ctx, realm, "wrong-token")
		testcheck.ErrorIs(t, err, framehost.ErrFenced, "invalid credential classification")
	}
	canceled, cancel := context.WithCancel(e.ctx)
	cancel()
	if _, err := e.bridge.ResumeRealm(canceled, credentials.Realm, credentials.ResumeToken); !errors.Is(err, context.Canceled) || errors.Is(err, framehost.ErrFenced) {
		t.Fatalf("cancellation cause was lost: %v", err)
	}
	testcheck.NoError(t, e.store.Close())
	if _, err := e.bridge.ResumeRealm(e.ctx, credentials.Realm, credentials.ResumeToken); err == nil || errors.Is(err, framehost.ErrFenced) {
		t.Fatalf("storage failure was reported as a credential refusal: %v", err)
	}
}

func TestReconnectTransientFailurePreservesRealm(t *testing.T) {
	for _, mode := range []string{"canceled", "recovery"} {
		t.Run(mode, func(t *testing.T) {
			e := openBridge(t, filepath.Join(t.TempDir(), "reconnect.db"), true)
			plan := e.start("component")
			request := browser.ReconnectRequest{Authority: plan.Authority, Realm: plan.Realm, Executions: []browser.Execution{plan.Execution}}
			if result, err := e.bridge.Reconnect(e.ctx, e.credentials.Token, request); err != nil || result.Mode != browser.Revalidated {
				t.Fatalf("positive control: %+v %v", result, err)
			}
			ctx := e.ctx
			var expected error
			switch mode {
			case "canceled":
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(e.ctx)
				cancel()
				expected = context.Canceled
			case "recovery":
				expected = framehost.ErrRecoveryRequired
				e.host.Admission().RequireRecovery(framehost.ErrFenced)
			}
			result, err := e.bridge.Reconnect(ctx, e.credentials.Token, request)
			if !errors.Is(err, expected) || result.Mode == browser.CleanupOnly {
				t.Fatalf("unavailable validation changed realm authority: %+v, %v", result, err)
			}
			if mode == "recovery" {
				testcheck.NoError(t, e.host.Admission().Recover(e.ctx, func(context.Context) error { return nil }))
			}
			result, err = e.bridge.Reconnect(e.ctx, e.credentials.Token, request)
			_, snapshotErr := e.bridge.Snapshot(e.ctx, e.credentials.Token, browser.SnapshotRequest{OperationID: "after-transient", Points: []string{e.first.Ref().Name}})
			if err != nil || result.Mode != browser.Revalidated || snapshotErr != nil {
				t.Fatalf("transient %s validation permanently sealed original realm: retry=%+v err=%v snapshot=%v", mode, result, err, snapshotErr)
			}
			testcheck.NoError(t, e.bridge.CloseSnapshot(e.ctx, e.credentials.Token, "after-transient"))
		})
	}
}

func TestReconnectStaleAuthoritySealsRealm(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "stale.db"), true)
	plan := e.start("component")
	authority := plan.Authority
	authority.Epoch = "previous-epoch"
	result, err := e.bridge.Reconnect(e.ctx, e.credentials.Token, browser.ReconnectRequest{Authority: authority, Realm: plan.Realm, Executions: []browser.Execution{plan.Execution}})
	if err != nil || result.Mode != browser.CleanupOnly {
		t.Fatalf("stale authority was not fenced: result=%+v err=%v", result, err)
	}
	_, err = e.bridge.Snapshot(e.ctx, e.credentials.Token, browser.SnapshotRequest{OperationID: "after-stale", Points: []string{e.first.Ref().Name}})
	testcheck.ErrorIs(t, err, framehost.ErrFenced, "stale authority kept the realm live")
}

func TestSharedStoreReservesSnapshotForItsOriginalRealm(t *testing.T) {
	e := openConfiguredBridge(t, filepath.Join(t.TempDir(), "receipt-identity.db"), true, func(config *browser.BridgeConfig) {
		config.MaxPending = 1
		config.Points = config.Points[:1]
	})
	other, err := browser.NewBridge(t.Context(), browser.BridgeConfig{Host: e.host, Source: testModules{}, Points: []framehost.ContractRef{e.first.Ref()}, MaxPending: 1})
	testcheck.NoError(t, err)
	bridges := []*browser.Bridge{e.bridge, other}
	credentials := make([]browser.Credentials, len(bridges))
	for i, bridge := range bridges {
		credentials[i], err = bridge.OpenRealm(e.ctx, fmt.Sprintf("open-realm-%d", i), "0123456789abcdef0123456789abcdef")
		testcheck.NoError(t, err)
		t.Cleanup(func() { testcheck.Check(t, bridge.SealRealm(e.ctx, credentials[i].Token)) })
	}
	type result struct {
		bridge   int
		snapshot browser.Snapshot
		err      error
	}
	for iteration := range 8 {
		request := browser.SnapshotRequest{OperationID: fmt.Sprintf("shared-capture-%d", iteration), Points: []string{e.first.Ref().Name}}
		start := make(chan struct{})
		completed := make(chan result, len(bridges))
		for i, bridge := range bridges {
			go func() {
				<-start
				snapshot, err := bridge.Snapshot(e.ctx, credentials[i].Token, request)
				completed <- result{bridge: i, snapshot: snapshot, err: err}
			}()
		}
		close(start)
		var accepted []result
		for range bridges {
			outcome := testcheck.Await(t, e.ctx, completed, "completed")
			if outcome.err == nil {
				accepted = append(accepted, outcome)
				continue
			}
			if errors.Is(outcome.err, sqlite.ErrIndeterminate) || !errors.Is(outcome.err, sqlite.ErrConflict) && !errors.Is(outcome.err, framehost.ErrFenced) {
				t.Fatalf("another Realm was not refused before capture: %v", outcome.err)
			}
		}
		if len(accepted) != 1 || accepted[0].snapshot.ID != request.OperationID {
			t.Fatalf("one operation acquired %d snapshot owners: %+v", len(accepted), accepted)
		}
		winner := accepted[0]
		testcheck.ErrorIs(t, bridges[winner.bridge].CloseSnapshot(e.ctx, credentials[winner.bridge].Token, winner.snapshot.ID), nil, "original snapshot could not close")
		for i, bridge := range bridges {
			fresh := snapshotRequest(e.first.Ref().Name)
			snapshot, err := bridge.Snapshot(e.ctx, credentials[i].Token, fresh)
			if err != nil || snapshot.ID != fresh.OperationID {
				t.Fatalf("bridge %d retained a stranded operation or lease: %+v, %v", i, snapshot, err)
			}
			testcheck.NoError(t, bridge.CloseSnapshot(e.ctx, credentials[i].Token, snapshot.ID))
		}
	}
}
