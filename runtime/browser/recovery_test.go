package browser_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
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
	"github.com/Tangerg/frame/sdk/go/value"
)

type childRecoveryProvider struct {
	Plan browser.LocalPlan   `json:"plan"`
	Use  browser.AcquiredUse `json:"use"`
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
	fixture := childRecoveryFixture{Parent: recoveryFixture{Credentials: e.credentials, Plan: parentPlan, Use: parent}}
	for _, id := range []string{"provider-a", "provider-b"} {
		plan := e.start(id)
		root := frame.ExportRef{InstallationID: frame.InstallationID(id), Release: e.plugin.Revision(), UnitID: "view", Export: "preview", Contract: e.first.Ref()}
		binding, err := e.host.Plan(e.ctx, framehost.PlanRequest{Realm: e.credentials.Realm, Roots: []frame.ExportRef{root}})
		testcheck.NoError(t, err)
		child, err := e.bridge.AcquirePlan(e.ctx, e.credentials.Token, "child:"+id, binding, parent.Scope())
		testcheck.NoError(t, err)
		fixture.Providers = append(fixture.Providers, childRecoveryProvider{Plan: plan, Use: child})
	}
	otherPlan := e.start("unrelated")
	_, other := e.acquire(otherPlan, "unrelated-use")
	fixture.Unrelated = childRecoveryProvider{Plan: otherPlan, Use: other}
	testcheck.NoError(t, json.NewEncoder(os.Stdout).Encode(fixture))
	// The parent kills the actual process after it receives the durable Uses.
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
		t.Fatalf("receive original child Uses: %v\n%s", err, stderr.String())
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
	testcheck.NoError(t, e.host.Restore(e.ctx, []*frame.Plugin{e.plugin}))
	testcheck.Equal(t, len(e.host.Observations()), 0, "restoration created new executions for surviving browser objects")
	attempts, err := e.store.Attempts(e.ctx)
	if err != nil || len(attempts) != 4 {
		t.Fatalf("original execution attempts: %+v %v", attempts, err)
	}
	for _, record := range attempts {
		if record.Attempt.ID == fixture.Parent.Plan.ExecutionID {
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
		child, exists := uses[provider.Use.ID]
		if !exists || child.Released() || child.Approval.ParentID != fixture.Parent.Use.ID || child.Approval.ExecutionID != fixture.Parent.Plan.ExecutionID {
			t.Fatalf("crash lost the original delegated child owner: %+v", child)
		}
		dependencies := child.Approval.Binding.Dependencies()
		if len(dependencies) != 1 || dependencies[0].InstallationID != provider.Plan.Unit.Source.InstallationID || dependencies[0].Release != e.plugin.Revision() {
			t.Fatalf("child did not retain its additional exact provider: %+v", dependencies)
		}
	}
	assertDependencies := func(expected ...frame.InstallationID) {
		t.Helper()
		dependencies, err := e.store.ExecutionDependencies(e.ctx)
		testcheck.NoError(t, err)
		actual := make([]frame.InstallationID, 0, len(dependencies))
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
	projection, err := e.bridge.Poll(e.ctx, credentials.Token, browser.PollRequest{})
	if err != nil || !projection.Sealed {
		t.Fatalf("old Realm stayed open in the new epoch: %+v %v", projection, err)
	}
	_, err = e.bridge.Acquire(e.ctx, credentials.Token, browser.AcquireRequest{OperationID: "after-crash", Owner: fixture.Parent.Use.Scope()})
	testcheck.ErrorIs(t, err, framehost.ErrFenced, "old parent admitted new work after reconstruction")
	replacement, err := frame.Define(frame.Definition{Revision: value.Hash([]byte("replacement-browser-plugin")), Units: []frame.Unit{{Declaration: e.plugin.Units()[0].Declaration}}})
	testcheck.NoError(t, err)
	testcheck.ErrorIs(t, e.host.Replace(e.ctx, "provider-a", replacement, nil, nil), framehost.ErrRecoveryRequired, "replacement crossed unresolved original child protection")
	prove := func(exited browser.ExitScope) {
		t.Helper()
		if err := e.bridge.Prove(e.ctx, credentials.Token, exited); err != nil {
			t.Fatalf("original exit was not durably acknowledged: %v", err)
		}
	}
	first := fixture.Providers[0]
	second := fixture.Providers[1]
	foreign := browser.ExitScope{ExecutionID: first.Plan.ExecutionID, UseID: first.Use.ID}
	testcheck.ErrorIs(t, e.bridge.Prove(e.ctx, credentials.Token, foreign), framehost.ErrStaleBinding, "an execution released a Use that another one acquired")
	prove(first.Use.Scope())
	uses = readUses()
	if !uses[first.Use.ID].Released() || uses[second.Use.ID].Released() || uses[fixture.Parent.Use.ID].Released() || uses[fixture.Unrelated.Use.ID].Released() {
		t.Fatalf("child proof released another owner: %+v", uses)
	}
	prove(executionExit(first.Plan))
	assertDependencies("parent", "provider-b", "unrelated")
	parentProof := fixture.Parent.Use.Scope()
	prove(parentProof)
	prove(parentProof) // Lost acknowledgement reuses the same original evidence.
	uses = readUses()
	if !uses[fixture.Parent.Use.ID].Released() || !uses[second.Use.ID].Released() || uses[fixture.Unrelated.Use.ID].Released() {
		t.Fatalf("parent proof failed to settle exactly its delegated closure: %+v", uses)
	}
	attempts, err = e.store.Attempts(e.ctx)
	testcheck.NoError(t, err)
	for _, record := range attempts {
		if record.Attempt.ID != first.Plan.ExecutionID && record.ExitProven() {
			t.Fatalf("a subordinate Use proof released an independent execution: %+v", record)
		}
	}
	prove(executionExit(second.Plan))
	prove(executionExit(fixture.Parent.Plan))
	assertDependencies("unrelated")
	testcheck.ErrorIs(t, e.host.Replace(e.ctx, "provider-a", replacement, nil, nil), framehost.ErrRecoveryRequired, "partial cleanup reopened global recovery before all owners settled")
	prove(executionExit(fixture.Unrelated.Plan))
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
	testcheck.ErrorIs(t, e.host.Replace(e.ctx, "provider-a", replacement, nil, nil), nil, "confirmed original exits did not unblock replacement")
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
	_, use := e.acquire(plan, "last-use")
	testcheck.NoError(t, e.bridge.Prove(e.ctx, e.credentials.Token, use.Scope()))
	fault, err := sql.Open("sqlite", path)
	testcheck.NoError(t, err)
	t.Cleanup(func() {
		_, err := fault.Exec(`DROP TRIGGER IF EXISTS refuse_release`)
		testcheck.Check(t, err)
		testcheck.Check(t, fault.Close())
	})
	_, err = fault.Exec(`CREATE TRIGGER refuse_release BEFORE UPDATE OF proof ON frame_attempts BEGIN SELECT RAISE(ABORT, 'injected release failure'); END`)
	testcheck.NoError(t, err)
	proof := executionExit(plan)
	testcheck.Error(t, e.bridge.Prove(e.ctx, e.credentials.Token, proof), "fault did not reach durable release")
	for range 2 {
		pending, err := e.bridge.Poll(e.ctx, e.credentials.Token, browser.PollRequest{})
		if err != nil || len(pending.Plans) != 0 || len(pending.Fences) != 1 || pending.Fences[0] != executionExit(plan) {
			t.Fatalf("unsettled exit disappeared from complete projection: %+v %v", pending, err)
		}
		held, err := e.bridge.Retained(e.ctx)
		testcheck.NoError(t, err)
		if len(held) != 1 || held[0].Realm != pending.Realm || held[0].ExitScope != pending.Fences[0] {
			t.Fatalf("cannot identify the fenced execution after its last Use: %+v", held)
		}
	}
	_, err = fault.Exec(`DROP TRIGGER refuse_release`)
	testcheck.NoError(t, err)
	if err := e.bridge.Prove(e.ctx, e.credentials.Token, proof); err != nil {
		t.Fatalf("original proof did not settle: %v", err)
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

func TestInterruptedPublicationLeavesNothingBehind(t *testing.T) {
	point, err := frame.NewPoint[interruptedPublicationMetadata, browser.Object]("test.interrupted-publication", "1")
	testcheck.NoError(t, err)
	e := openBridge(t, filepath.Join(t.TempDir(), "state.db"), true)
	testcheck.NoError(t, e.host.Register(point))
	e.plugin, err = frame.Define(frame.Definition{Revision: value.Hash([]byte("interrupted-publication")), Units: []frame.Unit{{Declaration: frame.UnitDeclaration{ID: "view", Profile: frame.BrowserJS, Exports: []frame.ExportDeclaration{{Name: "preview", Contract: e.first.Ref()}, {Name: "theme", Contract: e.second.Ref()}, {Name: "interrupted", Contract: point.Ref()}}}}}})
	testcheck.NoError(t, err)
	plan, activated := e.beginActivation("publisher")
	report := e.readyReport(plan)
	report.Objects[2].MetadataJSON = `"safe"`
	testcheck.NoError(t, e.bridge.Ready(e.ctx, e.credentials.Token, report))
	testcheck.NoError(t, <-activated)
	request := e.dynamicMember(plan)
	request.Export.Contract, request.MetadataJSON = point.Ref(), `"panic"`
	done := make(chan struct{})
	var returned bool
	var panicked any
	go func() {
		defer close(done)
		defer func() { panicked = recover() }()
		_ = e.bridge.Publish(e.ctx, e.credentials.Token, request)
		returned = true
	}()
	testcheck.Await(t, e.ctx, done, "done")
	if returned || panicked != errPublicationCodec {
		t.Fatalf("unexpected interruption: returned=%v panic=%v", returned, panicked)
	}
	testcheck.Equal(t, e.published(point.Ref(), "dynamic"), false, "interrupted publication reached the catalog")
	request.MetadataJSON = `"safe"`
	testcheck.ErrorIs(t, e.bridge.Publish(e.ctx, e.credentials.Token, request), nil, "interrupted publication kept its object's name")
	testcheck.Equal(t, e.published(point.Ref(), "dynamic"), true, "acknowledged publication is not visible")
}

func TestResumedRealmPreservesItsExactBoundedIdentity(t *testing.T) {
	for _, test := range []struct {
		name  string
		realm framehost.RealmID
	}{
		{"punctuation", "realm.with.dots:1"},
		{"maximum length", framehost.RealmID(strings.Repeat("a", frame.MaxNameBytes))},
		{"unicode", "窗口.原始"},
	} {
		t.Run(test.name, func(t *testing.T) {
			e := openBridge(t, filepath.Join(t.TempDir(), "state.sqlite"), true)
			const resumeToken = "0123456789abcdef0123456789abcdef"
			_, err := e.store.RegisterRealm(e.ctx, sqlite.RealmCredential{ID: test.realm, OperationID: "original-realm", ResumeVerifier: value.Hash([]byte(resumeToken))})
			testcheck.NoError(t, err)
			credentials, err := e.bridge.ResumeRealm(e.ctx, test.realm, resumeToken)
			testcheck.NoError(t, err)
			projection, err := e.bridge.Poll(e.ctx, credentials.Token, browser.PollRequest{})
			if err != nil || projection.Realm != test.realm {
				t.Fatalf("resumed credential lost its Realm: %+v, %v", projection.Realm, err)
			}
		})
	}
}

func TestRealmCannotSettleAnotherRealmsExecution(t *testing.T) {
	const resumeToken = "0123456789abcdef0123456789abcdef"
	const original, foreign framehost.RealmID = "realm:epoch", "realm"
	path := filepath.Join(t.TempDir(), "state.sqlite")
	source := frame.UnitRef{InstallationID: "provider", Release: value.Hash([]byte("provider")), UnitID: "view"}
	earlier, err := sqlite.Open(t.Context(), sqlite.Config{Path: path, Admission: framehost.NewAdmission()})
	testcheck.NoError(t, err)
	attempt := framehost.Attempt{
		ID: "original-execution", Epoch: earlier.Epoch(), Source: source,
		Units: []framehost.UnitBinding{{Source: source, Configuration: value.Hash(nil)}},
		Realm: string(original), Profile: frame.BrowserJS, Scope: "original-scope", ScopeGeneration: 1, Generation: 1,
	}
	_, err = earlier.RecordAttempt(t.Context(), attempt)
	testcheck.NoError(t, err)
	for _, realm := range []framehost.RealmID{original, foreign} {
		_, err := earlier.RegisterRealm(t.Context(), sqlite.RealmCredential{ID: realm, OperationID: "open:" + string(realm), ResumeVerifier: value.Hash([]byte(resumeToken))})
		testcheck.NoError(t, err)
	}
	testcheck.NoError(t, earlier.Close())

	e := openBridge(t, path, true)
	for _, statement := range []struct {
		realm   framehost.RealmID
		want    error
		settled framehost.AttemptState
	}{
		{foreign, framehost.ErrStaleBinding, framehost.AttemptApproved},
		{original, nil, framehost.AttemptReleased},
	} {
		credentials, err := e.bridge.ResumeRealm(e.ctx, statement.realm, resumeToken)
		testcheck.NoError(t, err)
		testcheck.ErrorIs(t, e.bridge.Prove(e.ctx, credentials.Token, browser.ExitScope{ExecutionID: attempt.ID}), statement.want, "exit stated by "+string(statement.realm))
		record, err := e.store.Attempt(e.ctx, attempt.ID)
		testcheck.NoError(t, err)
		testcheck.Equal(t, record.State(), statement.settled, "protection after "+string(statement.realm))
	}
}

func TestResumeRealmPreservesCredentialReadFailures(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "state.sqlite"), false)
	t.Cleanup(func() { _ = e.store.Close() })
	credentials, err := e.bridge.OpenRealm(e.ctx, "realm", "0123456789abcdef0123456789abcdef")
	testcheck.NoError(t, err)
	for _, realm := range []framehost.RealmID{credentials.Realm, "missing"} {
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
