package browser_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/runtime/browser"
	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/sdk/go"
)

func (e *bridgeEnvironment) exitKind(plan browser.LocalPlan) string {
	e.t.Helper()
	record, err := e.store.Attempt(e.ctx, plan.ExecutionID)
	testcheck.NoError(e.t, err)
	if !record.ExitProven() {
		return ""
	}
	return record.Proof.Kind
}

func TestPollLeavesTheExitWithTheHost(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "state.sqlite"), true)
	plan, done := e.pendingUnit("pending")
	for range 2 {
		poll, err := e.bridge.Poll(e.ctx, e.credentials.Token, browser.PollRequest{})
		if err != nil || len(poll.Plans) != 1 || poll.Plans[0].ExecutionID != plan.ExecutionID {
			t.Fatalf("lost or deferred poll changed the pending plan: %+v %v", poll, err)
		}
	}
	testcheck.NoError(t, e.bridge.SealRealm(e.ctx, e.credentials.Token))
	testcheck.Error(t, <-done, "sealed preparation succeeded")
	testcheck.NoError(t, e.host.WaitInstanceRetired(e.ctx, plan.ExecutionID))
	testcheck.ErrorIs(t, e.serves(executionExit(plan)), framehost.ErrStaleBinding, "a settled plan was admitted")
	// A Runtime whose admission went unanswered states the exit in either case.
	testcheck.NoError(t, e.bridge.Prove(e.ctx, e.credentials.Token, executionExit(plan)))
	testcheck.Equal(t, e.exitKind(plan), "not-admitted", "the Host's own exit")
}

func TestExitStatedBeforeAdmissionForbidsALateOne(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "state.sqlite"), true)
	plan, done := e.pendingUnit("pending")
	testcheck.NoError(t, e.bridge.Prove(e.ctx, e.credentials.Token, executionExit(plan)))
	testcheck.ErrorIs(t, e.serves(executionExit(plan)), framehost.ErrStaleBinding, "a delayed admission started an exited execution")
	testcheck.Error(t, <-done, "exited preparation succeeded")
	testcheck.NoError(t, e.host.WaitInstanceRetired(e.ctx, plan.ExecutionID))
	testcheck.Equal(t, e.exitKind(plan), "not-admitted", "exit of an execution that never ran")
}

func TestAdmissionRetainsOriginalBrowserExitAcrossLostReply(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "state.sqlite"), true)
	plan, done := e.pendingUnit("pending")
	e.admit(plan)
	testcheck.NoError(t, e.bridge.SealRealm(e.ctx, e.credentials.Token))
	testcheck.Error(t, <-done, "sealed preparation succeeded")
	testcheck.Equal(t, e.exitKind(plan), "", "the Host's claim on an admitted execution")
	testcheck.ErrorIs(t, e.serves(executionExit(plan)), framehost.ErrStaleBinding, "a sealed Realm started an execution")
	poll, err := e.bridge.Poll(e.ctx, e.credentials.Token, browser.PollRequest{})
	if err != nil || len(poll.Plans) != 0 || len(poll.Fences) != 1 {
		t.Fatalf("admitted preparation did not retain its fence: %+v %v", poll, err)
	}
	testcheck.NoError(t, e.bridge.Prove(e.ctx, e.credentials.Token, executionExit(plan)))
	testcheck.Equal(t, e.exitKind(plan), "browser-execution", "exit of an admitted execution")
}

func TestAdmissionCanRepeatAfterItsValidationFailed(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "state.sqlite"), true)
	plan, done := e.pendingUnit("pending")
	failure := errors.New("recover the original authority")
	e.host.Admission().RequireRecovery(failure)
	testcheck.ErrorIs(t, e.serves(executionExit(plan)), failure, "validation failure was reported as an admission")
	testcheck.NoError(t, e.host.Admission().Recover(e.ctx, func(context.Context) error { return nil }))
	e.admit(plan)
	testcheck.NoError(t, e.bridge.Ready(e.ctx, e.credentials.Token, e.readyReport(plan)))
	testcheck.NoError(t, <-done)
}

func TestUncommittedNonAdmissionKeepsPendingOwner(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.sqlite")
	e := openBridge(t, path, true)
	plan, done := e.pendingUnit("pending")
	db, err := sql.Open("sqlite", path+"?_pragma=busy_timeout(5000)")
	testcheck.NoError(t, err)
	defer db.Close()
	_, err = db.Exec("CREATE TRIGGER refuse_admission_exit BEFORE UPDATE OF proof ON frame_attempts BEGIN SELECT RAISE(ABORT,'injected'); END")
	testcheck.NoError(t, err)
	testcheck.Error(t, e.bridge.SealRealm(e.ctx, e.credentials.Token), "uncommitted non-admission was acknowledged")
	testcheck.Error(t, e.bridge.Prove(e.ctx, e.credentials.Token, executionExit(plan)), "uncommitted exit was acknowledged")
	testcheck.Equal(t, e.exitKind(plan), "", "failed settlement")
	_, err = db.Exec("DROP TRIGGER refuse_admission_exit")
	testcheck.NoError(t, err)
	testcheck.NoError(t, e.bridge.Prove(e.ctx, e.credentials.Token, executionExit(plan)))
	testcheck.Equal(t, e.exitKind(plan), "not-admitted", "recovered settlement")
	testcheck.Error(t, <-done, "sealed preparation succeeded")
	testcheck.NoError(t, e.host.WaitInstanceRetired(e.ctx, plan.ExecutionID))
}

// Each order is pinned by its own test; this run lets the race detector see
// sealing and admission contend for the same exit owner.
func TestAdmissionAndRealmSealHaveOneExitOwner(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "state.sqlite"), true)
	plan, done := e.pendingUnit("pending")
	sealed := make(chan error, 1)
	go func() { sealed <- e.bridge.SealRealm(e.ctx, e.credentials.Token) }()
	admission := e.serves(executionExit(plan))
	testcheck.NoError(t, <-sealed)
	if kind := e.exitKind(plan); kind != "" && (admission == nil || kind != "not-admitted") {
		t.Fatalf("Host and browser both acquired exit ownership: %q %v", kind, admission)
	}
	testcheck.NoError(t, e.bridge.Prove(e.ctx, e.credentials.Token, executionExit(plan)))
	testcheck.Error(t, <-done, "sealed preparation succeeded")
	testcheck.NoError(t, e.host.WaitInstanceRetired(e.ctx, plan.ExecutionID))
}

func TestPendingAdmissionRecoveryHelper(t *testing.T) {
	path := os.Getenv("FRAME_ADMISSION_CRASH_DB")
	if path == "" {
		return
	}
	e := openBridge(t, path, false)
	plan, _ := e.pendingUnit("pending")
	if os.Getenv("FRAME_ADMISSION_CRASH_STATE") == "settled" {
		testcheck.NoError(t, e.bridge.SealRealm(e.ctx, e.credentials.Token))
	}
	testcheck.NoError(t, json.NewEncoder(os.Stdout).Encode(recoveryFixture{Credentials: e.credentials, Plan: plan}))
	os.Exit(0)
}

func TestReconstructedHostSettlesAPlanItNeverStarts(t *testing.T) {
	for state, kind := range map[string]string{"pending": "browser-execution", "settled": "not-admitted"} {
		t.Run(state, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "state.sqlite")
			command := exec.Command(os.Args[0], "-test.run=^TestPendingAdmissionRecoveryHelper$")
			command.Env = append(os.Environ(), "FRAME_ADMISSION_CRASH_DB="+path, "FRAME_ADMISSION_CRASH_STATE="+state)
			output, err := command.Output()
			if err != nil {
				t.Fatalf("helper: %v %s", err, output)
			}
			var fixture recoveryFixture
			testcheck.NoError(t, json.Unmarshal(output, &fixture))
			e := openBridge(t, path, true)
			credentials, err := e.bridge.ResumeRealm(e.ctx, fixture.Credentials.Realm, fixture.Credentials.ResumeToken)
			testcheck.NoError(t, err)
			testcheck.ErrorIs(t, e.bridge.Admit(e.ctx, credentials.Token, executionExit(fixture.Plan)), framehost.ErrStaleBinding, "an earlier Host's plan was started")
			testcheck.NoError(t, e.bridge.Prove(e.ctx, credentials.Token, executionExit(fixture.Plan)))
			testcheck.Equal(t, e.exitKind(fixture.Plan), kind, "original exit")
			dependencies, err := e.store.ExecutionDependencies(e.ctx)
			if err != nil || len(dependencies) != 0 {
				t.Fatalf("resolved original attempt retained protection: %+v %v", dependencies, err)
			}
		})
	}
}

func (e *bridgeEnvironment) beginUnitActivation(id string) (context.Context, <-chan error) {
	e.t.Helper()
	if e.credentials.Token == "" {
		credentials, err := e.bridge.OpenRealm(e.ctx, "capacity-realm", "0123456789abcdef0123456789abcdef")
		if err != nil {
			e.t.Fatal(err)
		}
		e.credentials = credentials
	}
	if _, err := e.host.Install(e.ctx, framehost.InstallationConfig{ID: frame.InstallationID(id), Plugin: e.plugin, Enabled: true}); err != nil {
		e.t.Fatal(err)
	}
	return e.startActivation(func() error {
		_, err := activate(e.ctx, e.host, framehost.PlanRequest{Realm: e.credentials.Realm, UnitRoots: []frame.UnitRef{{InstallationID: frame.InstallationID(id), Release: e.plugin.Revision(), UnitID: "view"}}})
		return err
	})
}

func (e *bridgeEnvironment) pendingUnit(id string) (browser.LocalPlan, <-chan error) {
	e.t.Helper()
	wait, done := e.beginUnitActivation(id)
	plan, err := e.waitForPlan(wait, frame.InstallationID(id))
	testcheck.NoError(e.t, err)
	return plan, done
}

func controlReply(t *testing.T, bridge *browser.Bridge, token, method string, input any) *httptest.ResponseRecorder {
	t.Helper()
	encoded, err := json.Marshal(input)
	testcheck.NoError(t, err)
	body, err := json.Marshal(browser.HTTPEnvelope{Protocol: browser.Protocol, Method: method, Input: encoded})
	testcheck.NoError(t, err)
	request := httptest.NewRequest(http.MethodPost, "/control", bytes.NewReader(body))
	request.Header.Set("Authorization", "Bearer "+token)
	response := httptest.NewRecorder()
	bridge.Handler().ServeHTTP(response, request)
	return response
}

func TestPlanCapacityIsRefusedBeforeExposure(t *testing.T) {
	const messageBytes = 4096
	e := openConfiguredBridge(t, filepath.Join(t.TempDir(), "state.sqlite"), true, func(config *browser.BridgeConfig) {
		config.MaxMessageBytes = messageBytes
		config.PublicConfiguration = func(context.Context, framehost.Setup) ([]byte, error) {
			return json.Marshal(strings.Repeat("x", 2*messageBytes))
		}
	})
	_, done := e.beginUnitActivation("oversized")
	testcheck.ErrorIs(t, <-done, frame.ErrCapacity, "unsendable plan was not refused")
	poll, err := e.bridge.Poll(e.ctx, e.credentials.Token, browser.PollRequest{})
	if err != nil || len(poll.Plans) != 0 || len(poll.Fences) != 0 {
		t.Fatalf("refused plan escaped its nondelivery owner: %+v %v", poll, err)
	}
	dependencies, err := e.store.ExecutionDependencies(e.ctx)
	if err != nil || len(dependencies) != 0 {
		t.Fatalf("unsent plan retained execution protection: %+v %v", dependencies, err)
	}
}

func TestCompletePendingProjectionReservesEncodedBytesAndReturnsCapacityOnRelease(t *testing.T) {
	const messageBytes = 16 << 10
	e := openConfiguredBridge(t, filepath.Join(t.TempDir(), "state.sqlite"), true, func(config *browser.BridgeConfig) {
		config.MaxMessageBytes = messageBytes
		config.PublicConfiguration = func(context.Context, framehost.Setup) ([]byte, error) {
			return json.Marshal(strings.Repeat("<", 600))
		}
	})
	var last browser.Poll
	limit := 1
	for index := 0; ; index++ {
		if index > limit {
			t.Fatal("pending projection exceeded the encoded plan budget without refusing activation")
		}
		id := fmt.Sprintf("pending-%04d", index)
		wait, _ := e.beginUnitActivation(id)
		plan, planErr := e.waitForPlan(wait, frame.InstallationID(id))
		var err error
		last, err = e.bridge.Poll(e.ctx, e.credentials.Token, browser.PollRequest{})
		testcheck.NoError(t, err)
		encoded, err := json.Marshal(last)
		if err != nil || len(encoded) > messageBytes {
			t.Fatalf("complete poll cannot be transported: %d %v", len(encoded), err)
		}
		if errors.Is(planErr, context.Canceled) {
			testcheck.ErrorIs(t, context.Cause(wait), frame.ErrCapacity, "activation ended before exposure")
			break
		}
		testcheck.NoError(t, planErr)
		e.plans = append(e.plans, plan)
		if index == 0 {
			encoded, err := json.Marshal(plan)
			testcheck.NoError(t, err)
			limit = messageBytes/len(encoded) + 1
		}
		if response := controlReply(t, e.bridge, e.credentials.Token, "admit", executionExit(plan)); response.Code != http.StatusOK {
			t.Fatalf("pending plan cannot be admitted: %d %s", response.Code, response.Body.String())
		}
	}
	if len(last.Plans) < 2 || len(last.Plans) != len(e.plans) {
		t.Fatalf("incomplete pending projection: plans=%d admitted=%d", len(last.Plans), len(e.plans))
	}
	testcheck.NoError(t, e.bridge.Prove(e.ctx, e.credentials.Token, executionExit(last.Plans[0])))
	replacement, _ := e.pendingUnit("replacement")
	e.admit(replacement)
}

func TestHTTPMessageLimitIncludesTheCompleteEnvelope(t *testing.T) {
	const messageBytes = 8192
	e := openConfiguredBridge(t, filepath.Join(t.TempDir(), "state.sqlite"), true, func(config *browser.BridgeConfig) { config.MaxMessageBytes = messageBytes })
	e.start("host")
	if e.credentials.MaxMessageBytes != messageBytes {
		t.Fatalf("bootstrap did not project the protocol budget: %+v", e.credentials)
	}
	for _, extra := range []int{0, 1} {
		body := []byte(controlBody(`"method":"poll","input":{}`))
		body = append(body, bytes.Repeat([]byte(" "), messageBytes+extra-len(body))...)
		request := httptest.NewRequest(http.MethodPost, "/control", bytes.NewReader(body))
		request.Header.Set("Authorization", "Bearer "+e.credentials.Token)
		response := httptest.NewRecorder()
		e.bridge.Handler().ServeHTTP(response, request)
		want := http.StatusOK
		if extra != 0 {
			want = http.StatusRequestEntityTooLarge
		}
		if response.Code != want {
			t.Fatalf("envelope size %d returned %d, want %d: %s", len(body), response.Code, want, response.Body.String())
		}
	}
}

func TestPendingExecutionsAreBounded(t *testing.T) {
	e := openConfiguredBridge(t, filepath.Join(t.TempDir(), "state.sqlite"), true, func(config *browser.BridgeConfig) { config.MaxPending = 1 })
	first, _ := e.pendingUnit("first")
	_, refused := e.beginUnitActivation("second")
	testcheck.ErrorIs(t, <-refused, frame.ErrCapacity, "a second execution passed the only place")
	testcheck.NoError(t, e.bridge.Prove(e.ctx, e.credentials.Token, executionExit(first)))
	third, _ := e.pendingUnit("third")
	e.admit(third)
}

// fences waits until the projection asks for as many exits.
func (e *bridgeEnvironment) fences(count int) []browser.ExitScope {
	e.t.Helper()
	var request browser.PollRequest
	for {
		poll, err := e.bridge.Poll(e.ctx, e.credentials.Token, request)
		testcheck.NoError(e.t, err)
		if len(poll.Fences) == count {
			return poll.Fences
		}
		request.After = poll.Revision
	}
}

func TestLostProviderEndsOnlyTheUsesThatBorrowIt(t *testing.T) {
	setups := make(map[string]framehost.Setup)
	e := openConfiguredBridge(t, filepath.Join(t.TempDir(), "state.sqlite"), true, func(config *browser.BridgeConfig) {
		config.PublicConfiguration = func(_ context.Context, setup framehost.Setup) ([]byte, error) {
			setups[setup.InstanceID()] = setup
			return nil, nil
		}
	})
	consumer, provider := e.start("consumer"), e.start("provider")
	_, own := e.acquire(consumer, "own")
	plan, err := e.host.Plan(e.ctx, framehost.PlanRequest{Realm: e.credentials.Realm, Roots: []frame.ExportRef{provider.Unit.Source.Export("preview", e.first.Ref())}})
	testcheck.NoError(t, err)
	borrow := func(operation string) browser.ExitScope {
		t.Helper()
		acquired, err := e.bridge.AcquirePlan(e.ctx, e.credentials.Token, operation, plan, executionExit(consumer))
		testcheck.NoError(t, err)
		return acquired.Scope()
	}
	borrowed, unclaimed := borrow("borrowed"), borrow("unclaimed")
	testcheck.NoError(t, e.serves(borrowed))

	setups[provider.ExecutionID].Lifetime().BeginClose(errors.New("provider lost"))
	fenced := e.fences(2)
	if !slices.Contains(fenced, borrowed) || !slices.Contains(fenced, executionExit(provider)) {
		t.Fatalf("a lost provider asked for %+v", fenced)
	}
	testcheck.Error(t, e.serves(unclaimed), "a Runtime took over a Use the Host had to settle")
	testcheck.ErrorIs(t, e.serves(executionExit(consumer)), nil, "a lost provider ended its consumer")
	testcheck.ErrorIs(t, e.serves(own.Scope()), nil, "a lost provider ended another Use")

	testcheck.NoError(t, e.bridge.Prove(e.ctx, e.credentials.Token, borrowed))
	testcheck.NoError(t, e.bridge.Prove(e.ctx, e.credentials.Token, executionExit(provider)))
	testcheck.NoError(t, e.host.WaitInstanceRetired(e.ctx, provider.ExecutionID))
	for id, released := range map[string]bool{borrowed.UseID: true, unclaimed.UseID: true, own.ID: false} {
		use, err := e.store.Use(e.ctx, id)
		testcheck.NoError(t, err)
		testcheck.Equal(t, use.Released(), released, "durable release of "+id)
	}
}
