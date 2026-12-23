package browser_test

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/runtime/browser"
	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/sdk/go"
	"github.com/Tangerg/frame/sdk/go/value"
)

func TestReadyReplayIsScopedToTheAuthenticatedRealm(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "store.db"), true)
	report := e.readyReport(e.start("publisher"))
	other, err := e.bridge.OpenRealm(e.ctx, "other", "fedcba9876543210fedcba9876543210")
	testcheck.NoError(t, err)
	absent := report
	absent.ExecutionID = "absent"
	for name, attempted := range map[string]browser.ReadyReport{"foreign": report, "absent": absent} {
		testcheck.ErrorIs(t, e.bridge.Ready(e.ctx, other.Token, attempted), framehost.ErrStaleBinding, name+" execution accepted readiness")
	}
	testcheck.ErrorIs(t, e.bridge.Ready(e.ctx, e.credentials.Token, report), nil, "the original Realm lost its acceptance")
}

func TestReadyBelongsToTheOriginalRuntimeAdmission(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "store.db"), true)
	plan, activated := e.pendingUnit("pending-runtime")
	report := e.readyReport(plan)
	testcheck.ErrorIs(t, e.bridge.Ready(e.ctx, e.credentials.Token, report), framehost.ErrStaleBinding, "Ready preceded Runtime admission")
	e.admit(plan)
	for range 2 {
		testcheck.ErrorIs(t, e.bridge.Ready(e.ctx, e.credentials.Token, report), nil, "original Ready was not accepted")
	}
	testcheck.NoError(t, <-activated)
	if poll, err := e.bridge.Poll(e.ctx, e.credentials.Token, browser.PollRequest{}); err != nil || len(poll.Plans) != 0 {
		t.Fatalf("accepted Ready returned to pending preparation: %+v, %v", poll, err)
	}
}

func TestReadyRefusesAReportThatDiffersFromItsDeclaredExports(t *testing.T) {
	tests := []struct {
		name   string
		change func(*browser.ReadyReport)
	}{
		{"unnamed object", func(report *browser.ReadyReport) { report.Objects[0].ObjectID = "" }},
		{"missing export", func(report *browser.ReadyReport) { report.Objects = report.Objects[1:] }},
		{"repeated export", func(report *browser.ReadyReport) { report.Objects[1] = report.Objects[0] }},
		{"additional export", func(report *browser.ReadyReport) {
			extra := report.Objects[0]
			extra.Export = "extra"
			report.Objects = append(report.Objects, extra)
		}},
		{"missing point metadata", func(report *browser.ReadyReport) { report.Objects[0].MetadataJSON = "" }},
		{"malformed point metadata", func(report *browser.ReadyReport) { report.Objects[0].MetadataJSON = "{" }},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			e := openBridge(t, filepath.Join(t.TempDir(), "store.db"), true)
			plan, activated := e.beginActivation("publisher")
			report := e.readyReport(plan)
			test.change(&report)
			testcheck.ErrorIs(t, e.bridge.Ready(e.ctx, e.credentials.Token, report), frame.ErrContractMismatch, "inconsistent report was accepted")
			testcheck.ErrorIs(t, e.bridge.Ready(e.ctx, e.credentials.Token, e.readyReport(plan)), nil, "valid report could not finish original preparation")
			testcheck.NoError(t, <-activated)
		})
	}
}

func TestReadyAcceptanceSurvivesRetirement(t *testing.T) {
	for _, revoke := range []struct {
		name string
		run  func(*bridgeEnvironment, browser.LocalPlan) error
	}{
		{"instance retirement", func(e *bridgeEnvironment, plan browser.LocalPlan) error {
			return e.host.RetireInstance(e.ctx, plan.ExecutionID)
		}},
		{"realm sealing", func(e *bridgeEnvironment, _ browser.LocalPlan) error {
			return e.bridge.SealRealm(e.ctx, e.credentials.Token)
		}},
	} {
		t.Run(revoke.name, func(t *testing.T) {
			e := openBridge(t, filepath.Join(t.TempDir(), "store.db"), true)
			plan := e.start("publisher")
			report := e.readyReport(plan)
			testcheck.NoError(t, revoke.run(e, plan))
			testcheck.Equal(t, e.fences(1)[0], executionExit(plan), "retired scope")
			testcheck.ErrorIs(t, e.serves(executionExit(plan)), framehost.ErrStaleBinding, "retired execution was admitted again")
			for range 2 {
				testcheck.ErrorIs(t, e.bridge.Ready(e.ctx, e.credentials.Token, report), nil, "retirement replaced the accepted Ready result")
			}
			changed := e.readyReport(plan)
			changed.Objects[0].MetadataJSON = `{"label":"replacement"}`
			testcheck.ErrorIs(t, e.bridge.Ready(e.ctx, e.credentials.Token, changed), frame.ErrConflict, "retirement permitted another Ready payload")
			snapshot, err := e.host.Snapshot(e.ctx, e.credentials.Realm, e.first.Ref())
			testcheck.NoError(t, err)
			candidates, err := framehost.Candidates(snapshot, e.first)
			if err != nil || len(candidates) != 0 {
				t.Fatalf("Ready replay republished retired exports: %+v, %v", candidates, err)
			}
		})
	}
}

func TestSealedRealmCannotAcceptItsFirstReadyReport(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "store.db"), true)
	plan, activated := e.beginActivation("publisher")
	testcheck.NoError(t, e.bridge.SealRealm(e.ctx, e.credentials.Token))
	testcheck.ErrorIs(t, e.bridge.Ready(e.ctx, e.credentials.Token, e.readyReport(plan)), framehost.ErrStaleBinding, "sealed Realm admitted a new Ready report")
	testcheck.Error(t, <-activated, "sealed preparation published its exports")
	record, err := e.store.Attempt(e.ctx, plan.ExecutionID)
	if err != nil || record.ExitProven() {
		t.Fatalf("Ready refusal replaced the Runtime's exit obligation: %+v, %v", record, err)
	}
}

var readyMetadataBoundary func()

type foldedMetadata string

func (foldedMetadata) JSONSchemaModel() any { return "" }
func (m foldedMetadata) MarshalJSON() ([]byte, error) {
	return json.Marshal(string(m))
}
func (m *foldedMetadata) UnmarshalJSON(raw []byte) error {
	var decoded string
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return err
	}
	*m = foldedMetadata(strings.ToLower(decoded))
	return nil
}

type boundaryMetadata string

func (boundaryMetadata) JSONSchemaModel() any { return "" }
func (m boundaryMetadata) MarshalJSON() ([]byte, error) {
	return json.Marshal(string(m))
}
func (m *boundaryMetadata) UnmarshalJSON(raw []byte) error {
	var decoded string
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return err
	}
	if readyMetadataBoundary != nil {
		readyMetadataBoundary()
	}
	*m = boundaryMetadata(decoded)
	return nil
}

func TestReadyRevalidatesAfterMetadataPreparation(t *testing.T) {
	for _, boundary := range []struct {
		name          string
		cancelRequest bool
	}{
		{name: "cancellation", cancelRequest: true},
		{name: "recovery"},
	} {
		t.Run(boundary.name, func(t *testing.T) {
			e := openBridge(t, filepath.Join(t.TempDir(), "metadata.db"), true)
			point, err := frame.NewPoint[boundaryMetadata, browser.Object]("test.metadata-admission", "1")
			testcheck.NoError(t, err)
			testcheck.NoError(t, e.host.Register(point))
			e.plugin, err = frame.Define(frame.Definition{
				Revision: value.Hash([]byte("metadata-admission")), Units: []frame.Unit{{Declaration: frame.UnitDeclaration{
					ID: "view", Profile: frame.BrowserJS, Exports: []frame.ExportDeclaration{
						{Name: "preview", Contract: e.first.Ref()}, {Name: "theme", Contract: e.second.Ref()}, {Name: "guarded", Contract: point.Ref()},
					},
				}}},
			})
			testcheck.NoError(t, err)
			plan, activated := e.beginActivation("publisher")
			report := e.readyReport(plan)
			report.Objects[2].MetadataJSON = `"Original"`
			ctx, cancel := context.WithCancel(e.ctx)
			defer cancel()
			cause := framehost.ErrRecoveryRequired
			readyMetadataBoundary = func() { e.host.Admission().RequireRecovery(cause) }
			if boundary.cancelRequest {
				cause = context.Canceled
				readyMetadataBoundary = cancel
			}
			err = e.bridge.Ready(ctx, e.credentials.Token, report)
			readyMetadataBoundary = nil
			testcheck.ErrorIs(t, err, cause, "metadata preparation advanced Ready")
			testcheck.NoError(t, e.host.Admission().Recover(e.ctx, func(context.Context) error { return nil }))
			testcheck.ErrorIs(t, e.bridge.Ready(e.ctx, e.credentials.Token, report), nil, "original report did not resume")
			testcheck.NoError(t, <-activated)
		})
	}
}

func TestPortablePublicationsPreserveOriginalWireMetadata(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "metadata.db"), true)
	capability, err := frame.AdmitCapability(frame.CapabilityDescriptor{
		Protocol: frame.CapabilityProtocol, Reference: "test.metadata-value",
		Methods: []frame.MethodDescriptor{
			{
				Name: "read", Kind: frame.Query, Input: []byte(`{"type":"string"}`), Output: []byte(`{"type":"string"}`),
			},
		},
	})
	testcheck.NoError(t, err)
	service, err := frame.NewPortableContract[browser.Object]("1", capability)
	testcheck.NoError(t, err)
	point, err := frame.NewPortablePoint[foldedMetadata]("test.precise-metadata", "1", []byte(`{"type":"string"}`), service)
	testcheck.NoError(t, err)
	testcheck.NoError(t, e.host.Register(service, point))
	e.plugin, err = frame.Define(frame.Definition{
		Revision: value.Hash([]byte("precise-metadata")),
		Units: []frame.Unit{{Declaration: frame.UnitDeclaration{
			ID: "view", Profile: frame.BrowserJS, Exports: []frame.ExportDeclaration{
				{Name: "preview", Contract: e.first.Ref()},
				{Name: "theme", Contract: e.second.Ref()},
				{Name: "precise", Contract: point.Ref()},
			},
		}}},
	})
	testcheck.NoError(t, err)
	plan, activated := e.beginActivation("publisher")
	report := e.readyReport(plan)
	const originalMetadata = `"Original"`
	report.Objects[2].MetadataJSON = originalMetadata
	testcheck.NoError(t, e.bridge.Ready(e.ctx, e.credentials.Token, report))
	testcheck.NoError(t, <-activated)
	request := e.dynamicMember(plan)
	request.Export.Contract, request.MetadataJSON = point.Ref(), originalMetadata
	testcheck.NoError(t, e.bridge.Publish(e.ctx, e.credentials.Token, request))
	snapshot, err := e.host.Snapshot(e.ctx, "", point.Ref())
	testcheck.NoError(t, err)
	candidates, err := snapshot.Candidates(point.Ref())
	if err != nil || len(candidates) != 2 {
		t.Fatalf("published metadata: candidates=%d, error=%v", len(candidates), err)
	}
	for _, candidate := range candidates {
		encoded := candidate.MetadataJSON().String()
		if encoded != originalMetadata {
			t.Errorf("Go projection rewrote %s metadata: got=%s, want=%s", candidate.Source().Export, encoded, originalMetadata)
		}
	}
}

func TestOptionalSlotInPolledPlanCarriesItsAbsentContract(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "store.db"), true)
	service, err := frame.NewContract[browser.Object]("test.optional", "1")
	testcheck.NoError(t, err)
	testcheck.NoError(t, e.host.Register(service))
	e.plugin, err = frame.Define(frame.Definition{
		Revision: value.Hash([]byte("optional-consumer")),
		Units: []frame.Unit{{Declaration: frame.UnitDeclaration{
			ID: "view", Profile: frame.BrowserJS,
			Exports: []frame.ExportDeclaration{{Name: "preview", Contract: e.first.Ref()}},
			Imports: []frame.ImportDeclaration{{Slot: "files", Contract: service.Ref(), Optional: true}},
		}}},
	})
	testcheck.NoError(t, err)
	plan, done := e.pendingUnit("consumer")
	imports := plan.Unit.Imports
	if len(imports) != 1 {
		t.Fatalf("polled imports: %+v", imports)
	}
	slot := imports[0]
	if slot.Slot != "files" || slot.Absent == nil || *slot.Absent != service.Ref() || slot.Local != "" || slot.Remote != nil {
		t.Fatalf("approved absence: %+v", slot)
	}
	e.admit(plan)
	testcheck.NoError(t, e.bridge.Ready(e.ctx, e.credentials.Token, e.readyReport(plan)))
	testcheck.NoError(t, <-done)
}

func TestBridgeFreshPlanPreservesPreparationPremises(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "store.db"), true)
	optional, err := frame.NewContract[browser.Object]("test.optional", "1")
	testcheck.NoError(t, err)
	testcheck.NoError(t, e.host.Register(optional))
	consumer, err := frame.Define(frame.Definition{Revision: value.Hash([]byte("optional-browser")), Units: []frame.Unit{{Declaration: frame.UnitDeclaration{
		ID: "view", Profile: frame.BrowserJS,
		Exports: []frame.ExportDeclaration{{Name: "preview", Contract: e.first.Ref()}},
		Imports: []frame.ImportDeclaration{{Slot: "optional", Contract: optional.Ref(), Optional: true}},
	}}}})
	testcheck.NoError(t, err)
	_, err = e.host.Install(e.ctx, framehost.InstallationConfig{ID: "consumer", Plugin: consumer, Enabled: true})
	testcheck.NoError(t, err)
	e.credentials, err = e.bridge.OpenRealm(e.ctx, "prepared-realm", "0123456789abcdef0123456789abcdef")
	testcheck.NoError(t, err)
	root := frame.ExportRef{InstallationID: "consumer", Release: consumer.Revision(), UnitID: "view", Export: "preview", Contract: e.first.Ref()}
	plan, err := e.host.Plan(e.ctx, framehost.PlanRequest{Realm: e.credentials.Realm, Roots: []frame.ExportRef{root}})
	testcheck.NoError(t, err)
	provider, err := frame.Define(frame.Definition{Revision: value.Hash([]byte("late-provider")), Units: []frame.Unit{{Declaration: frame.UnitDeclaration{ID: "provider", Profile: frame.BrowserJS, Exports: []frame.ExportDeclaration{{Name: "optional", Contract: optional.Ref()}}}}}})
	testcheck.NoError(t, err)
	_, err = e.host.Install(e.ctx, framehost.InstallationConfig{ID: "late", Plugin: provider, Enabled: true})
	testcheck.NoError(t, err)
	_, err = e.bridge.AcquirePlan(e.ctx, e.credentials.Token, "prepared-use", plan, browser.ExitScope{})
	testcheck.ErrorIs(t, err, framehost.ErrStaleBinding, "browser adapter converted a fresh plan into a restored binding")
	attempts, err := e.store.Attempts(e.ctx)
	if err != nil || len(attempts) != 0 {
		t.Fatalf("stale browser plan created an execution: %+v, %v", attempts, err)
	}
}

func TestBridgeAcquiresDeclarationPlanInItsOriginalRealm(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "store.db"), true)
	execution := e.start("component")
	root := frame.ExportRef{InstallationID: "component", Release: e.plugin.Revision(), UnitID: "view", Export: "preview", Contract: e.first.Ref()}
	plan, err := e.host.Plan(e.ctx, framehost.PlanRequest{Realm: e.credentials.Realm, Roots: []frame.ExportRef{root}})
	testcheck.NoError(t, err)
	acquired, err := e.bridge.AcquirePlan(e.ctx, e.credentials.Token, "component-use", plan, browser.ExitScope{})
	testcheck.NoError(t, err)
	repeated, err := e.bridge.AcquirePlan(e.ctx, e.credentials.Token, "component-use", plan, browser.ExitScope{})
	if err != nil || repeated.ID != acquired.ID || acquired.Owner != executionExit(execution) || len(acquired.Objects) != 1 {
		t.Fatalf("original plan lost its execution or repeated its Use: %+v, %+v, %v", acquired, repeated, err)
	}
	_, err = e.bridge.AcquirePlan(e.ctx, e.credentials.Token, "component-use", plan, executionExit(execution))
	testcheck.ErrorIs(t, err, frame.ErrConflict, "one operation named two owners")
	testcheck.NoError(t, e.bridge.Prove(e.ctx, e.credentials.Token, acquired.Scope()))
}

func TestActivateUnitOnlyDispatchesIntoTheAuthenticatedRealm(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "store.db"), true)
	original := e.start("component")
	root := original.Unit.Source
	if got, err := e.bridge.ActivateUnit(e.ctx, e.credentials.Token, root); err != nil || got != executionExit(original) {
		t.Fatalf("activation returned a different execution: %+v %v", got, err)
	}
	other, err := e.bridge.OpenRealm(e.ctx, "other-window", "abcdef0123456789abcdef0123456789")
	testcheck.NoError(t, err)
	idle, err := e.bridge.Poll(e.ctx, other.Token, browser.PollRequest{})
	testcheck.NoError(t, err)
	done := make(chan error, 1)
	go func() {
		_, err := e.bridge.ActivateUnit(e.ctx, other.Token, root)
		done <- err
	}()
	poll, err := e.bridge.Poll(e.ctx, other.Token, browser.PollRequest{After: idle.Revision})
	if err != nil || len(poll.Plans) != 1 || poll.Realm != other.Realm || poll.Plans[0].ExecutionID == original.ExecutionID {
		t.Fatalf("activation crossed Realms: %+v %v", poll, err)
	}
	testcheck.NoError(t, e.bridge.SealRealm(e.ctx, other.Token))
	testcheck.Error(t, <-done, "sealed activation handed off an execution")
	for _, token := range []string{"invalid", other.Token} {
		if got, err := e.bridge.ActivateUnit(e.ctx, token, root); !errors.Is(err, framehost.ErrFenced) || got != (browser.ExitScope{}) {
			t.Fatalf("invalid credential activated a unit: %+v %v", got, err)
		}
	}
}

func TestBrowserActivationRefusesNativeRootBeforeSetup(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "store.db"), true)
	var called atomic.Bool
	plugin, err := frame.Define(frame.Definition{Revision: value.Hash([]byte("native")), Units: []frame.Unit{{
		Declaration: frame.UnitDeclaration{ID: "native", Profile: frame.NativeGo, Exports: []frame.ExportDeclaration{{Name: "preview", Contract: e.first.Ref()}}},
		Setup: func(context.Context, frame.Setup) ([]frame.ExportValue, error) {
			called.Store(true)
			return nil, errors.New("native setup dispatched")
		},
	}}})
	testcheck.NoError(t, err)
	installed, err := e.host.Install(e.ctx, framehost.InstallationConfig{ID: "native", Plugin: plugin, Enabled: true})
	testcheck.NoError(t, err)
	credentials, err := e.bridge.OpenRealm(e.ctx, "window", "abcdef0123456789abcdef0123456789")
	testcheck.NoError(t, err)
	root := installed.Unit("native")
	_, err = e.bridge.ActivateUnit(e.ctx, credentials.Token, root)
	testcheck.ErrorIs(t, err, framehost.ErrUnavailable, "native activation")
	plan, err := e.host.Plan(e.ctx, framehost.PlanRequest{Realm: credentials.Realm, Roots: []frame.ExportRef{root.Export("preview", e.first.Ref())}})
	testcheck.NoError(t, err)
	_, err = e.bridge.AcquirePlan(e.ctx, credentials.Token, "native-use", plan, browser.ExitScope{})
	testcheck.ErrorIs(t, err, framehost.ErrUnavailable, "native acquisition")
	if called.Load() {
		t.Fatal("a browser root dispatched native setup")
	}
}

func TestReadyValidationFailureRetainsItsCauseAndOriginalReport(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "store.db"), true)
	plan, activated := e.beginActivation("publisher")
	report := e.readyReport(plan)
	cancelled, cancel := context.WithCancel(e.ctx)
	cancel()
	testcheck.ErrorIs(t, e.bridge.Ready(cancelled, e.credentials.Token, report), context.Canceled, "cancelled validation accepted Ready")
	e.host.Admission().RequireRecovery(errors.New("interrupted storage acknowledgement"))
	testcheck.ErrorIs(t, e.bridge.Ready(e.ctx, e.credentials.Token, report), framehost.ErrRecoveryRequired, "recovering Host accepted Ready")
	testcheck.NoError(t, e.host.Admission().Recover(e.ctx, func(context.Context) error { return nil }))
	testcheck.ErrorIs(t, e.bridge.Ready(e.ctx, e.credentials.Token, report), nil, "original Ready report did not recover")
	testcheck.NoError(t, <-activated)
}

func TestPublicationIsEvaluatedAnewAfterATemporaryFailure(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "store.db"), true)
	request := e.dynamicMember(e.start("publisher"))
	e.host.Admission().RequireRecovery(errors.New("interrupted storage acknowledgement"))
	testcheck.ErrorIs(t, e.bridge.Publish(e.ctx, e.credentials.Token, request), framehost.ErrRecoveryRequired, "recovering Host published")
	testcheck.NoError(t, e.host.Admission().Recover(e.ctx, func(context.Context) error { return nil }))
	testcheck.Equal(t, e.published(e.first.Ref(), "dynamic"), false, "failed publication changed the catalog")
	for range 2 {
		testcheck.ErrorIs(t, e.bridge.Publish(e.ctx, e.credentials.Token, request), nil, "the same request stayed failed after recovery")
	}
	testcheck.Equal(t, e.published(e.first.Ref(), "dynamic"), true, "acknowledged publication is not visible")
	request.MetadataJSON = `{"label":"changed"}`
	testcheck.ErrorIs(t, e.bridge.Publish(e.ctx, e.credentials.Token, request), frame.ErrConflict, "one object named two publications")
}

func TestWithdrawalConvergesOnTheOriginalPublication(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "store.db"), true)
	plan := e.start("publisher")
	request := e.dynamicMember(plan)
	request.ObjectID = strings.Repeat("<", frame.MaxNameBytes)
	withdrawal := browser.Withdrawal{ExecutionID: plan.ExecutionID, ObjectID: request.ObjectID}
	testcheck.ErrorIs(t, e.bridge.Withdraw(e.ctx, e.credentials.Token, withdrawal), nil, "withdrawal of a publication that never happened")
	testcheck.NoError(t, e.bridge.Publish(e.ctx, e.credentials.Token, request))
	foreign, err := e.bridge.OpenRealm(e.ctx, "foreign", "0123456789abcdef0123456789abcdef")
	testcheck.NoError(t, err)
	testcheck.NoError(t, e.bridge.Withdraw(e.ctx, foreign.Token, withdrawal))
	cancelled, cancel := context.WithCancel(e.ctx)
	cancel()
	testcheck.ErrorIs(t, e.bridge.Withdraw(cancelled, e.credentials.Token, withdrawal), context.Canceled, "cancelled withdrawal was acknowledged")
	testcheck.Equal(t, e.published(e.first.Ref(), "dynamic"), true, "another Realm or a cancelled request withdrew the publication")
	for range 2 {
		testcheck.ErrorIs(t, e.bridge.Withdraw(e.ctx, e.credentials.Token, withdrawal), nil, "withdrawal did not converge after cancellation")
	}
	testcheck.Equal(t, e.published(e.first.Ref(), "dynamic"), false, "acknowledged withdrawal left the publication visible")
	request.ObjectID = "replacement"
	testcheck.NoError(t, e.bridge.Publish(e.ctx, e.credentials.Token, request))
	testcheck.NoError(t, e.bridge.Withdraw(e.ctx, e.credentials.Token, withdrawal))
	testcheck.Equal(t, e.published(e.first.Ref(), "dynamic"), true, "old withdrawal removed the replacement")
}
