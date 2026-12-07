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
	"reflect"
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

func pendingBrowserPlan(e *bridgeEnvironment, id string) (browser.LocalPlan, <-chan error) {
	e.t.Helper()
	done := beginBrowserActivation(e, id)
	for {
		poll, err := e.bridge.Poll(e.ctx, e.credentials.Token, browser.PollRequest{})
		if err != nil {
			e.t.Fatal(err)
		}
		for _, plan := range poll.Plans {
			if plan.Unit.Source.InstallationID == framehost.InstallationID(id) {
				return plan, done
			}
		}
		select {
		case err := <-done:
			e.t.Fatalf("activation ended before its plan: %v", err)
		case <-e.ctx.Done():
			e.t.Fatal(e.ctx.Err())
		case <-time.After(time.Millisecond):
		}
	}
}

func TestPollKeepsUnadmittedExitWithHost(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "state.sqlite"), true)
	plan, done := pendingBrowserPlan(e, "pending")
	for range 2 {
		poll, err := e.bridge.Poll(e.ctx, e.credentials.Token, browser.PollRequest{})
		if err != nil || len(poll.Plans) != 1 || poll.Plans[0].Execution != plan.Execution {
			t.Fatalf("lost or deferred poll changed the pending plan: %+v %v", poll, err)
		}
	}
	proof := executionProof(plan)
	_, err := e.bridge.Prove(e.ctx, e.credentials.Token, proof)
	testcheck.ErrorIs(t, err, framehost.ErrStaleBinding, "unadmitted plan acquired a browser proof owner")
	_, err = e.store.ExitProof(e.ctx, plan.Execution.ID, proof.CloseID)
	testcheck.ErrorIs(t, err, sql.ErrNoRows, "refused proof changed durable evidence")
	testcheck.NoError(t, e.bridge.SealRealm(e.ctx, e.credentials.Token))
	if err := <-done; err == nil {
		t.Fatal("sealed preparation succeeded")
	}
	testcheck.NoError(t, e.host.WaitInstanceRetired(e.ctx, plan.Execution.ID))
	admission, err := e.bridge.AdmitPlan(e.ctx, e.credentials.Token, plan)
	if err != nil || admission.Decision != browser.PlanNotAdmitted || admission.Realm != plan.Realm || admission.Execution != plan.Execution {
		t.Fatalf("original non-admission was not recoverable: %+v %v", admission, err)
	}
	record, err := e.store.Attempt(e.ctx, plan.Execution.ID)
	if err != nil || !record.ExitProven() || record.Proof.Kind != "not-admitted" {
		t.Fatalf("poll transferred the Host's exit ownership: %+v %v", record, err)
	}
	_, err = e.bridge.Prove(e.ctx, e.credentials.Token, proof)
	testcheck.ErrorIs(t, err, framehost.ErrStaleBinding, "settled non-admission accepted a competing proof")
}

func TestAdmissionRetainsOriginalBrowserExitAcrossLostReply(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "state.sqlite"), true)
	plan, done := pendingBrowserPlan(e, "pending")
	e.admit(plan)
	testcheck.NoError(t, e.bridge.SealRealm(e.ctx, e.credentials.Token))
	if err := <-done; err == nil {
		t.Fatal("sealed preparation succeeded")
	}
	record, err := e.store.Attempt(e.ctx, plan.Execution.ID)
	if err != nil || record.ExitProven() {
		t.Fatalf("Host replaced the admitted browser's proof: %+v %v", record, err)
	}
	admission, err := e.bridge.AdmitPlan(e.ctx, e.credentials.Token, plan)
	if err != nil || admission.Decision != browser.PlanCleanupRequired {
		t.Fatalf("lost admission reply lost the original obligation: %+v %v", admission, err)
	}
	poll, err := e.bridge.Poll(e.ctx, e.credentials.Token, browser.PollRequest{})
	if err != nil || len(poll.Plans) != 0 || len(poll.Fences) != 1 {
		t.Fatalf("admitted preparation did not retain its fence: %+v %v", poll, err)
	}
	_, err = e.bridge.Prove(e.ctx, e.credentials.Token, executionProof(plan))
	testcheck.NoError(t, err)
	admission, err = e.bridge.AdmitPlan(e.ctx, e.credentials.Token, plan)
	if err != nil || admission.Decision != browser.PlanSettled {
		t.Fatalf("settled execution was relabeled never admitted: %+v %v", admission, err)
	}
}

func TestReconnectBeforeFirstAdmissionPreservesTheRealm(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "state.sqlite"), true)
	live := e.start("live")
	pending, done := pendingBrowserPlan(e, "pending")
	request := browser.ReconnectRequest{Authority: e.credentials.Authority, Realm: e.credentials.Realm, Executions: []browser.Execution{live.Execution, pending.Execution}}
	result, err := e.bridge.Reconnect(e.ctx, e.credentials.Token, request)
	if err != nil || result.Mode != browser.Revalidated || len(result.Executions) != 2 {
		t.Fatalf("pending local owner sealed an otherwise current Realm: %+v %v", result, err)
	}
	_, err = e.bridge.Prove(e.ctx, e.credentials.Token, executionProof(pending))
	testcheck.ErrorIs(t, err, framehost.ErrStaleBinding, "reconnect advanced the plan's admission")
	_, grant := e.acquire(live, "after-reconnect")
	_, err = e.bridge.Prove(e.ctx, e.credentials.Token, useProof(live, grant))
	testcheck.NoError(t, err)
	testcheck.NoError(t, e.bridge.SealRealm(e.ctx, e.credentials.Token))
	if err := <-done; err == nil {
		t.Fatal("sealed preparation succeeded")
	}
	admission, err := e.bridge.AdmitPlan(e.ctx, e.credentials.Token, pending)
	if err != nil || admission.Decision != browser.PlanNotAdmitted {
		t.Fatalf("reconnect took the Host's original non-admission proof: %+v %v", admission, err)
	}
}

func TestAdmissionPreservesValidationFailureAndOriginalExitOwner(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "state.sqlite"), true)
	plan, done := pendingBrowserPlan(e, "pending")
	failure := errors.New("recover the original authority")
	e.host.Admission().RequireRecovery(failure)
	admission, err := e.bridge.AdmitPlan(e.ctx, e.credentials.Token, plan)
	if !errors.Is(err, failure) || admission.Decision != "" {
		t.Fatalf("validation failure was replaced with a successful decision: %+v %v", admission, err)
	}
	admission, err = e.bridge.AdmitPlan(e.ctx, e.credentials.Token, plan)
	if err != nil || admission.Decision != browser.PlanCleanupRequired {
		t.Fatalf("failed validation lost the already reserved browser owner: %+v %v", admission, err)
	}
	e.plans = append(e.plans, plan)
	_, err = e.bridge.Prove(e.ctx, e.credentials.Token, executionProof(plan))
	testcheck.NoError(t, err)
	if err := <-done; err == nil {
		t.Fatal("failed preparation succeeded")
	}
}

func TestUncommittedNonAdmissionKeepsPendingOwner(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.sqlite")
	e := openBridge(t, path, true)
	plan, done := pendingBrowserPlan(e, "pending")
	db, err := sql.Open("sqlite", path+"?_pragma=busy_timeout(5000)")
	testcheck.NoError(t, err)
	defer db.Close()
	if _, err := db.Exec("CREATE TRIGGER refuse_admission_exit BEFORE UPDATE OF proof ON frame_attempts BEGIN SELECT RAISE(ABORT,'injected'); END"); err != nil {
		t.Fatal(err)
	}
	if err := e.bridge.SealRealm(e.ctx, e.credentials.Token); err == nil {
		t.Fatal("uncommitted non-admission was acknowledged")
	}
	if admission, err := e.bridge.AdmitPlan(e.ctx, e.credentials.Token, plan); err == nil || admission.Decision != "" {
		t.Fatalf("storage failure discarded the pending local owner: %+v %v", admission, err)
	}
	record, err := e.store.Attempt(e.ctx, plan.Execution.ID)
	if err != nil || record.ExitProven() {
		t.Fatalf("failed settlement changed original protection: %+v %v", record, err)
	}
	_, err = db.Exec("DROP TRIGGER refuse_admission_exit")
	testcheck.NoError(t, err)
	admission, err := e.bridge.AdmitPlan(e.ctx, e.credentials.Token, plan)
	if err != nil || admission.Decision != browser.PlanNotAdmitted {
		t.Fatalf("original non-admission did not settle after recovery: %+v %v", admission, err)
	}
	if err := <-done; err == nil {
		t.Fatal("sealed preparation succeeded")
	}
	testcheck.NoError(t, e.host.WaitInstanceRetired(e.ctx, plan.Execution.ID))
}

func TestAdmissionAndRealmSealHaveOneExitOwner(t *testing.T) {
	for index := range 8 {
		t.Run(fmt.Sprint(index), func(t *testing.T) {
			e := openBridge(t, filepath.Join(t.TempDir(), "state.sqlite"), true)
			plan, done := pendingBrowserPlan(e, "pending")
			start := make(chan struct{})
			sealed := make(chan error, 1)
			go func() {
				<-start
				sealed <- e.bridge.SealRealm(e.ctx, e.credentials.Token)
			}()
			close(start)
			admission, err := e.bridge.AdmitPlan(e.ctx, e.credentials.Token, plan)
			testcheck.NoError(t, err)
			testcheck.NoError(t, <-sealed)
			record, err := e.store.Attempt(e.ctx, plan.Execution.ID)
			testcheck.NoError(t, err)
			if record.ExitProven() {
				if admission.Decision != browser.PlanNotAdmitted || record.Proof.Kind != "not-admitted" {
					t.Fatalf("Host and browser both acquired exit ownership: %+v %+v", admission, record)
				}
			} else {
				if admission.Decision != browser.PlanAdmitted && admission.Decision != browser.PlanCleanupRequired {
					t.Fatalf("unsettled attempt lost its browser owner: %+v %+v", admission, record)
				}
				e.plans = append(e.plans, plan)
				_, err := e.bridge.Prove(e.ctx, e.credentials.Token, executionProof(plan))
				testcheck.NoError(t, err)
			}
			if err := <-done; err == nil {
				t.Fatal("sealed preparation succeeded")
			}
			testcheck.NoError(t, e.host.WaitInstanceRetired(e.ctx, plan.Execution.ID))
		})
	}
}

func TestPendingAdmissionRecoveryHelper(t *testing.T) {
	path := os.Getenv("FRAME_ADMISSION_CRASH_DB")
	if path == "" {
		return
	}
	e := openBridge(t, path, false)
	plan, _ := pendingBrowserPlan(e, "pending")
	switch os.Getenv("FRAME_ADMISSION_CRASH_STATE") {
	case "admitted":
		e.admit(plan)
	case "notAdmitted":
		testcheck.NoError(t, e.bridge.SealRealm(e.ctx, e.credentials.Token))
	}
	testcheck.NoError(t, json.NewEncoder(os.Stdout).Encode(recoveryFixture{Credentials: e.credentials, Plan: plan}))
	os.Exit(0)
}

func TestReconstructedHostResolvesOriginalPendingAdmission(t *testing.T) {
	for _, state := range []string{"unresolved", "admitted", "notAdmitted"} {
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
			admission, err := e.bridge.AdmitPlan(e.ctx, credentials.Token, fixture.Plan)
			want := browser.PlanCleanupRequired
			if state == "notAdmitted" {
				want = browser.PlanNotAdmitted
			}
			if err != nil || admission.Decision != want || admission.Authority != credentials.Authority || admission.Authority == fixture.Plan.Authority || admission.Execution != fixture.Plan.Execution || admission.Realm != fixture.Plan.Realm {
				t.Fatalf("old attempt was recreated or relabeled: %+v %v", admission, err)
			}
			for _, change := range []func(*browser.LocalPlan){
				func(plan *browser.LocalPlan) { plan.Execution.Generation += "0" },
				func(plan *browser.LocalPlan) { plan.ScopeGeneration += "0" },
				func(plan *browser.LocalPlan) { plan.Authority.Epoch = credentials.Authority.Epoch },
			} {
				forged := fixture.Plan
				change(&forged)
				_, err := e.bridge.AdmitPlan(e.ctx, credentials.Token, forged)
				testcheck.ErrorIs(t, err, framehost.ErrStaleBinding, "recovery accepted another original identity")
			}
			if want == browser.PlanCleanupRequired {
				_, err := e.bridge.Prove(e.ctx, credentials.Token, executionProof(fixture.Plan))
				testcheck.NoError(t, err)
				admission, err = e.bridge.AdmitPlan(e.ctx, credentials.Token, fixture.Plan)
				if err != nil || admission.Decision != browser.PlanSettled {
					t.Fatalf("original proof did not settle pending admission: %+v %v", admission, err)
				}
			}
			dependencies, err := e.store.ExecutionDependencies(e.ctx)
			if err != nil || len(dependencies) != 0 {
				t.Fatalf("resolved original attempt retained protection: %+v %v", dependencies, err)
			}
		})
	}
}

func beginBrowserActivation(e *bridgeEnvironment, id string) <-chan error {
	e.t.Helper()
	if e.credentials.Token == "" {
		credentials, err := e.bridge.OpenRealm(e.ctx, "capacity-realm", "0123456789abcdef0123456789abcdef")
		if err != nil {
			e.t.Fatal(err)
		}
		e.credentials = credentials
	}
	if _, err := e.host.Install(e.ctx, framehost.InstallationConfig{ID: framehost.InstallationID(id), Plugin: e.plugin, Enabled: true}); err != nil {
		e.t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := e.host.ActivateUnit(e.ctx, e.credentials.Realm.HostRealm(), framehost.UnitRef{InstallationID: framehost.InstallationID(id), Release: e.plugin.Revision(), UnitID: "view"})
		done <- err
	}()
	return done
}

func controlReply(t *testing.T, bridge *browser.Bridge, token, method string, input any) *httptest.ResponseRecorder {
	t.Helper()
	encoded, err := json.Marshal(input)
	testcheck.NoError(t, err)
	body, err := json.Marshal(browser.HTTPEnvelope{Method: method, Input: encoded})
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
	done := beginBrowserActivation(e, "oversized")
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

// The exit proof is bounded by its own evidence limit, so a request budget
// that once refused this plan neither refuses it nor blocks its release.
func TestAdmittedExecutionCanPersistMaximumExitIdentity(t *testing.T) {
	const requestBytes = 4096
	for _, spelling := range []struct{ name, character string }{
		{"HTML", "<"}, {"quote", `"`}, {"backslash", `\`},
	} {
		t.Run(spelling.name, func(t *testing.T) {
			e := openBridgeEnvironment(t, sqlite.Config{Path: filepath.Join(t.TempDir(), "state.sqlite"), MaxRequestBytes: requestBytes}, true, nil)
			plan := e.start("component")
			proof := executionProof(plan)
			proof.CloseID = strings.Repeat(spelling.character, frame.MaxNameBytes)
			ack, err := e.bridge.Prove(e.ctx, e.credentials.Token, proof)
			if err != nil || !ack.Recorded {
				t.Fatalf("admitted execution cannot settle original proof: %+v %v", ack, err)
			}
			ack, err = e.bridge.Prove(e.ctx, e.credentials.Token, proof)
			if err != nil || !ack.Recorded {
				t.Fatalf("original proof cannot be observed: %+v %v", ack, err)
			}
			testcheck.NoError(t, e.host.WaitInstanceRetired(e.ctx, plan.Execution.ID))
			e.plans = nil
		})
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
	refused := false
	for index := 0; index <= limit; index++ {
		id := fmt.Sprintf("pending-%04d", index)
		done := beginBrowserActivation(e, id)
		observed := false
		for !observed && !refused {
			var err error
			last, err = e.bridge.Poll(e.ctx, e.credentials.Token, browser.PollRequest{})
			testcheck.NoError(t, err)
			encoded, err := json.Marshal(last)
			if err != nil || len(encoded) > messageBytes {
				t.Fatalf("complete poll cannot be transported: %d %v", len(encoded), err)
			}
			for _, plan := range last.Plans {
				if plan.Unit.Source.InstallationID != framehost.InstallationID(id) {
					continue
				}
				observed = true
				e.plans = append(e.plans, plan)
				if index == 0 {
					encoded, err := json.Marshal(plan)
					testcheck.NoError(t, err)
					limit = messageBytes/len(encoded) + 1
				}
				if response := controlReply(t, e.bridge, e.credentials.Token, "admitPlan", plan); response.Code != http.StatusOK {
					t.Fatalf("pending plan cannot be admitted: %d %s", response.Code, response.Body.String())
				}
			}
			if observed {
				break
			}
			select {
			case err := <-done:
				testcheck.ErrorIs(t, err, frame.ErrCapacity, "activation ended before exposure")
				refused = true
			case <-e.ctx.Done():
				t.Fatal(e.ctx.Err())
			case <-time.After(time.Millisecond):
			}
		}
		if refused {
			break
		}
	}
	if !refused || len(last.Plans) < 2 {
		t.Fatalf("pending bytes were not bounded as an aggregate: plans=%d refused=%t", len(last.Plans), refused)
	}
	executions := make([]browser.Execution, 0, len(last.Plans))
	for _, plan := range last.Plans {
		executions = append(executions, plan.Execution)
	}
	reconnect := browser.ReconnectRequest{Authority: e.credentials.Authority, Realm: e.credentials.Realm, Executions: executions}
	if response := controlReply(t, e.bridge, e.credentials.Token, "reconnect", reconnect); response.Code != http.StatusOK || response.Body.Len() > messageBytes {
		t.Fatalf("complete recovery cannot be transported: %d %s", response.Code, response.Body.String())
	}
	_, err := e.bridge.Prove(e.ctx, e.credentials.Token, executionProof(last.Plans[0]))
	testcheck.NoError(t, err)
	done := beginBrowserActivation(e, "replacement")
	for {
		poll, err := e.bridge.Poll(e.ctx, e.credentials.Token, browser.PollRequest{})
		testcheck.NoError(t, err)
		for _, plan := range poll.Plans {
			if plan.Unit.Source.InstallationID == "replacement" {
				e.admit(plan)
				return
			}
		}
		select {
		case err := <-done:
			t.Fatalf("released projection did not return capacity: %v", err)
		case <-e.ctx.Done():
			t.Fatal(e.ctx.Err())
		case <-time.After(time.Millisecond):
		}
	}
}

func TestHTTPMessageLimitIncludesTheCompleteEnvelope(t *testing.T) {
	const messageBytes = 8192
	e := openConfiguredBridge(t, filepath.Join(t.TempDir(), "state.sqlite"), true, func(config *browser.BridgeConfig) { config.MaxMessageBytes = messageBytes })
	e.start("host")
	if e.credentials.MaxMessageBytes != messageBytes {
		t.Fatalf("bootstrap did not project the protocol budget: %+v", e.credentials)
	}
	for _, extra := range []int{0, 1} {
		body := []byte(`{"method":"poll","input":{"wait":false}}`)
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

func TestFullRealmHistoryRefusesNewEffectsAndPreservesOriginalCleanup(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "history.db"), true)
	plan := e.start("publisher")
	acquisition, grant := e.acquire(plan, "original-use")
	publication := browser.PublicationRequest{
		OperationID: "dynamic", Authority: plan.Authority, Realm: plan.Realm, Execution: plan.Execution,
		Object: browser.ObjectRef{ObjectID: "dynamic-object", Export: browser.LocalExport{
			InstanceID: plan.Execution.ID, Name: "dynamic", Contract: e.first.Ref(),
		}},
		MetadataJSON: `{"label":"dynamic"}`,
	}
	published, err := e.bridge.Publish(e.ctx, e.credentials.Token, publication)
	if err != nil || published.Decision != browser.Accepted {
		t.Fatalf("publish before capacity: %+v, %v", published, err)
	}
	blocked := e.selectionRequest(plan, "unadmitted-use")
	const defaultHistoryBytes = 256 << 20
	const fillerID = "reserved-history"
	fillerDigest := value.Hash([]byte(fillerID))
	var used int64
	testcheck.NoError(t, e.store.Read(e.ctx, func(reader sqlite.Reader) error {
		return reader.QueryRowContext(e.ctx, `SELECT coalesce((SELECT sum(history_bytes) FROM frame_realms),0)+coalesce((SELECT sum(history_bytes) FROM frame_realm_receipts),0)`).Scan(&used)
	}))
	_, err = e.store.ReserveRealmReceipt(e.ctx, fillerID, fillerDigest, defaultHistoryBytes-used-int64(len(fillerID)+len(fillerDigest.String())))
	testcheck.NoError(t, err)
	_, err = e.bridge.Snapshot(e.ctx, e.credentials.Token, snapshotRequest(e.first.Ref().Name))
	testcheck.ErrorIs(t, err, frame.ErrCapacity, "new capture escaped history capacity")
	_, err = e.bridge.Acquire(e.ctx, e.credentials.Token, blocked)
	testcheck.ErrorIs(t, err, frame.ErrCapacity, "new Use escaped history capacity")
	replay := browser.SnapshotRequest{OperationID: blocked.SnapshotID, Points: []string{e.first.Ref().Name, e.second.Ref().Name}}
	if _, err := e.bridge.Snapshot(e.ctx, e.credentials.Token, replay); err != nil {
		t.Fatalf("refused admission consumed the original selection: %v", err)
	}
	replayed, err := e.bridge.Acquire(e.ctx, e.credentials.Token, acquisition)
	if err != nil || !reflect.DeepEqual(replayed, grant) {
		t.Fatalf("full history prevented original admission observation: %+v, %v", replayed, err)
	}
	publication.OperationID = "unadmitted-publication"
	_, err = e.bridge.Publish(e.ctx, e.credentials.Token, publication)
	testcheck.ErrorIs(t, err, frame.ErrCapacity, "new publication escaped history capacity")
	_, err = e.host.Publication(plan.Execution.ID, publication.OperationID)
	testcheck.ErrorIs(t, err, framehost.ErrUnavailable, "capacity rejection followed a publication effect")
	_, err = e.bridge.OpenRealm(e.ctx, "another-realm", "abcdef0123456789abcdef0123456789")
	testcheck.ErrorIs(t, err, frame.ErrCapacity, "new Realm escaped history capacity")
	resumed, err := e.bridge.OpenRealm(e.ctx, "open-test", "0123456789abcdef0123456789abcdef")
	if err != nil || resumed != e.credentials {
		t.Fatalf("original Realm could not resume at capacity: %+v, %v", resumed, err)
	}
	if err := e.bridge.CloseSnapshot(e.ctx, e.credentials.Token, blocked.SnapshotID); err != nil {
		t.Fatalf("accepted snapshot could not close at capacity: %v", err)
	}
	withdrawal := browser.Withdrawal{Authority: plan.Authority, OperationID: published.Publication.OperationID}
	if result, err := e.bridge.Withdraw(e.ctx, e.credentials.Token, withdrawal); err != nil || result.Decision != browser.Accepted {
		t.Fatalf("accepted publication could not withdraw at capacity: %+v, %v", result, err)
	}
	proof := executionProof(plan)
	proof.ScopeKind, proof.PublicationOperationID = browser.PublicationScope, published.Publication.OperationID
	proof.CloseID = "publication-close"
	if result, err := e.bridge.Prove(e.ctx, e.credentials.Token, proof); err != nil || !result.Recorded {
		t.Fatalf("accepted publication could not release at capacity: %+v, %v", result, err)
	}
	if result, err := e.bridge.Prove(e.ctx, e.credentials.Token, useProof(plan, grant)); err != nil || !result.Recorded {
		t.Fatalf("accepted Use could not release at capacity: %+v, %v", result, err)
	}
	if result, err := e.bridge.Withdraw(e.ctx, e.credentials.Token, withdrawal); err != nil || result.Decision != browser.Accepted {
		t.Fatalf("late withdrawal could not observe proven cleanup: %+v, %v", result, err)
	}
}

func TestRefusedRouteDoesNotConsumeHostCapacity(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	admission := framehost.NewAdmission()
	store, err := sqlite.Open(ctx, sqlite.Config{Path: filepath.Join(t.TempDir(), "routes.db"), Admission: admission})
	testcheck.NoError(t, err)
	host, err := framehost.New(ctx, framehost.Config{Authority: store, Limits: framehost.Limits{MaxEventRoutes: 1}})
	testcheck.NoError(t, err)
	bridge, err := browser.NewBridge(t.Context(), browser.BridgeConfig{Host: host, Source: testModules{}, MaxMessageBytes: 6500})
	testcheck.NoError(t, err)
	testcheck.NoError(t, host.RegisterDriver(bridge))
	credentials, err := bridge.OpenRealm(ctx, "route-realm", "0123456789abcdef0123456789abcdef")
	testcheck.NoError(t, err)
	e := &bridgeEnvironment{t: t, ctx: ctx, store: store, host: host, bridge: bridge, credentials: credentials}
	t.Cleanup(func() {
		cleanup, stop := context.WithTimeout(context.Background(), 2*time.Second)
		defer stop()
		for _, plan := range e.plans {
			if _, err := bridge.Prove(cleanup, credentials.Token, executionProof(plan)); err != nil {
				t.Error(err)
			}
			testcheck.Check(t, host.WaitInstanceRetired(cleanup, plan.Execution.ID))
		}
		if result, err := host.Close(cleanup); !result.Released {
			t.Errorf("Host cleanup: %+v, %v", result, err)
		}
		testcheck.Check(t, store.Close())
	})
	acquire := func(id, operation, name, version string) (browser.UseGrant, browser.LocalExport) {
		t.Helper()
		event, err := framehost.NewEvent[string](name, version)
		testcheck.NoError(t, err)
		testcheck.NoError(t, host.Register(event))
		plugin, err := framehost.Define(framehost.Definition{Revision: value.Hash([]byte(id)), Units: []framehost.Unit{{Declaration: framehost.UnitDeclaration{ID: "emitter", Profile: framehost.BrowserJS, Exports: []framehost.ExportDeclaration{{Name: "ping", Contract: event.Ref()}}}}}})
		testcheck.NoError(t, err)
		_, err = host.Install(ctx, framehost.InstallationConfig{ID: framehost.InstallationID(id), Plugin: plugin, Enabled: true})
		testcheck.NoError(t, err)
		root := framehost.ExportRef{InstallationID: framehost.InstallationID(id), Release: plugin.Revision(), UnitID: "emitter", Export: "ping", Contract: event.Ref()}
		plan, err := host.PlanWith(ctx, credentials.Realm.HostRealm(), nil, root)
		testcheck.NoError(t, err)
		type result struct {
			grant browser.UseGrant
			err   error
		}
		acquired := make(chan result, 1)
		go func() {
			grant, err := bridge.AcquirePlan(ctx, credentials.Token, operation, plan, "")
			acquired <- result{grant, err}
		}()
		local := e.pendingPlan(framehost.InstallationID(id))
		e.admit(local)
		export := browser.LocalExport{InstanceID: local.Execution.ID, Name: "ping", Contract: event.Ref()}
		report := browser.ReadyReport{OperationID: "ready-" + id, Authority: local.Authority, Realm: local.Realm, Execution: local.Execution, Objects: []browser.PreparedObject{{Object: browser.ObjectRef{Export: export, ObjectID: id + "-object"}}}}
		if result, err := bridge.Ready(ctx, credentials.Token, report); err != nil || result.Decision != browser.Accepted {
			t.Fatalf("ready %s: %+v %v", id, result, err)
		}
		resultValue := <-acquired
		if resultValue.err != nil {
			t.Fatalf("acquire %s: %v", id, resultValue.err)
		}
		return resultValue.grant, export
	}
	escaped := strings.Repeat("<", frame.MaxNameBytes)
	large, largeExport := acquire("large", escaped, escaped, escaped)
	small, smallExport := acquire("small", "acquire-small", "test.short-event", "1")
	_, err = bridge.Route(ctx, credentials.Token, large, largeExport, largeExport)
	testcheck.ErrorIs(t, err, frame.ErrCapacity, "large route expected bounded refusal")
	route, err := bridge.Route(ctx, credentials.Token, small, smallExport, smallExport)
	if err != nil {
		t.Fatalf("refused route retained the original Host slot: %v", err)
	}
	if _, err := bridge.ValidateRoute(ctx, credentials.Token, route); err != nil {
		t.Fatalf("valid route did not retain its original grant: %v", err)
	}
	_, err = bridge.Route(ctx, credentials.Token, small, smallExport, smallExport)
	testcheck.ErrorIs(t, err, frame.ErrCapacity, "second route exceeded the Host limit")
	mixed := route
	mixed.Use = large
	_, err = bridge.ValidateRoute(ctx, credentials.Token, mixed)
	testcheck.ErrorIs(t, err, framehost.ErrStaleBinding, "a different accepted Use validated the route")
	for index, grant := range []browser.UseGrant{large, small} {
		_, err := bridge.Prove(ctx, credentials.Token, useProof(e.plans[index], grant))
		testcheck.NoError(t, err)
	}
}
