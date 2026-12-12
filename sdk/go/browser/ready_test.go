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
	"github.com/Tangerg/frame/sdk/go"
	"github.com/Tangerg/frame/sdk/go/browser"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	"github.com/Tangerg/frame/sdk/go/sqlite"
	"github.com/Tangerg/frame/sdk/go/value"
)

func TestReadyReplayIsScopedToTheAuthenticatedRealm(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "store.db"), true)
	plan := e.start("publisher")
	other, err := e.bridge.OpenRealm(e.ctx, "other", "fedcba9876543210fedcba9876543210")
	testcheck.NoError(t, err)

	attempted := e.readyReport(plan)
	attempted.Realm = other.Realm
	foreign, err := e.bridge.Ready(e.ctx, other.Token, attempted)
	testcheck.NoError(t, err)
	attempted.Execution.ID = "absent"
	absent, err := e.bridge.Ready(e.ctx, other.Token, attempted)
	testcheck.NoError(t, err)
	testcheck.Equal(t, foreign, absent, "another realm observed a ready receipt")
	testcheck.Equal(t, foreign.Decision, browser.Rejected, "a foreign execution accepted readiness")

	original, err := e.bridge.Ready(e.ctx, e.credentials.Token, e.readyReport(plan))
	testcheck.NoError(t, err)
	testcheck.Equal(t, original.Decision, browser.Accepted, "the original realm lost its receipt")
}

func TestReadyBelongsToTheOriginalRuntimeAdmission(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "store.db"), true)
	plan, activated := e.pendingUnit("pending-runtime")
	report := e.readyReport(plan)
	if result, err := e.bridge.Ready(e.ctx, e.credentials.Token, report); err != nil || result.Decision != browser.Rejected {
		t.Fatalf("Ready preceded Runtime admission: %+v, %v", result, err)
	}
	e.admit(plan)
	for range 2 {
		if result, err := e.bridge.Ready(e.ctx, e.credentials.Token, report); err != nil || result.Decision != browser.Accepted {
			t.Fatalf("original Ready was not accepted: %+v, %v", result, err)
		}
	}
	testcheck.NoError(t, <-activated)
	report.OperationID = "replacement-ready"
	_, err := e.bridge.Ready(e.ctx, e.credentials.Token, report)
	testcheck.ErrorIs(t, err, sqlite.ErrConflict, "another Ready identity replaced the original result")
	if poll, err := e.bridge.Poll(e.ctx, e.credentials.Token, browser.PollRequest{}); err != nil || len(poll.Plans) != 0 {
		t.Fatalf("accepted Ready returned to pending preparation: %+v, %v", poll, err)
	}
}

func TestReadyPreservesEachObjectAndItsExactMetadataOwner(t *testing.T) {
	tests := []struct {
		name   string
		change func(*browser.ReadyReport)
	}{
		{"invalid object identity", func(report *browser.ReadyReport) {
			report.Objects[0].Object.ObjectID = "invalid object id"
		}},
		{"shared object identity", func(report *browser.ReadyReport) {
			report.Objects[1].Object.ObjectID = report.Objects[0].Object.ObjectID
		}},
		{"repeated export name", func(report *browser.ReadyReport) {
			report.Objects[1].Object.Export.Name = report.Objects[0].Object.Export.Name
		}},
		{"missing point metadata", func(report *browser.ReadyReport) {
			report.Objects[0].MetadataJSON = ""
		}},
		{"wrong instance", func(report *browser.ReadyReport) {
			report.Objects[0].Object.Export.InstanceID = "foreign"
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			e := openBridge(t, filepath.Join(t.TempDir(), "store.db"), true)
			plan, activated := e.beginActivation("publisher")
			report := e.readyReport(plan)
			test.change(&report)
			result, err := e.bridge.Ready(e.ctx, e.credentials.Token, report)
			if err != nil || result.Decision != browser.Rejected {
				t.Fatalf("inconsistent prepared identity was accepted: %+v %v", result, err)
			}
			if result, err := e.bridge.Ready(e.ctx, e.credentials.Token, e.readyReport(plan)); err != nil || result.Decision != browser.Accepted {
				t.Fatalf("valid report could not finish original preparation: %+v %v", result, err)
			}
			testcheck.NoError(t, <-activated)
		})
	}
}

func TestReadyPublishesAdditionalObjectWithItsOwnMetadata(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "store.db"), true)
	plan, activated := e.beginActivation("publisher")
	report := e.readyReport(plan)
	extra := report.Objects[0]
	extra.Object.ObjectID = "extra-object"
	extra.Object.Export.Name = "extra"
	extra.MetadataJSON = `{"label":"extra label"}`
	report.Objects = append(report.Objects, extra)
	if result, err := e.bridge.Ready(e.ctx, e.credentials.Token, report); err != nil || result.Decision != browser.Accepted {
		t.Fatalf("additional point object refused: %+v %v", result, err)
	}
	testcheck.NoError(t, <-activated)
	point := e.first
	if point.Ref() != extra.Object.Export.Contract {
		point = e.second
	}
	snapshot, err := e.host.SnapshotIn(e.ctx, plan.Realm, point.Ref())
	testcheck.NoError(t, err)
	candidates, err := framehost.Candidates(snapshot, point)
	testcheck.NoError(t, err)
	for _, candidate := range candidates {
		if candidate.Source().Export == "extra" && candidate.Metadata.Label == "extra label" {
			return
		}
	}
	t.Fatalf("published object lost its metadata: %+v", candidates)
}

func TestReadyAcceptanceSurvivesRetirement(t *testing.T) {
	for _, revoke := range []struct {
		name string
		run  func(*bridgeEnvironment, browser.LocalPlan) error
	}{
		{"instance retirement", func(e *bridgeEnvironment, plan browser.LocalPlan) error {
			return e.host.RetireInstance(e.ctx, plan.Execution.ID)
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
			var request browser.PollRequest
			for {
				poll, err := e.bridge.Poll(e.ctx, e.credentials.Token, request)
				testcheck.NoError(t, err)
				if len(poll.Fences) != 0 {
					testcheck.Equal(t, poll.Fences[0], plan.ScopeRef, "retired scope")
					break
				}
				request.After = poll.Revision
			}
			for range 2 {
				if result, err := e.bridge.Ready(e.ctx, e.credentials.Token, report); err != nil || result.Decision != browser.Accepted {
					t.Fatalf("retirement replaced the accepted Ready result: %+v, %v", result, err)
				}
			}
			changed := e.readyReport(plan)
			changed.OperationID = "replacement-ready"
			_, err := e.bridge.Ready(e.ctx, e.credentials.Token, changed)
			testcheck.ErrorIs(t, err, sqlite.ErrConflict, "retirement permitted Ready relabelling")
			changed = e.readyReport(plan)
			changed.Objects[0].MetadataJSON = `{"label":"replacement"}`
			_, err = e.bridge.Ready(e.ctx, e.credentials.Token, changed)
			testcheck.ErrorIs(t, err, sqlite.ErrConflict, "retirement permitted another Ready payload")
			snapshot, err := e.host.SnapshotIn(e.ctx, plan.Realm, e.first.Ref())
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
	if result, err := e.bridge.Ready(e.ctx, e.credentials.Token, e.readyReport(plan)); err != nil || result.Decision != browser.Rejected {
		t.Fatalf("sealed Realm admitted a new Ready report: %+v, %v", result, err)
	}
	testcheck.Error(t, <-activated, "sealed preparation published its exports")
	record, err := e.store.Attempt(e.ctx, plan.Execution.ID)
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
			point, err := framehost.NewPoint[boundaryMetadata, browser.Object]("test.metadata-admission", "1")
			testcheck.NoError(t, err)
			testcheck.NoError(t, e.host.Register(point))
			e.plugin, err = framehost.Define(framehost.Definition{
				Revision: value.Hash([]byte("metadata-admission")), Units: []framehost.Unit{{Declaration: framehost.UnitDeclaration{
					ID: "view", Profile: framehost.BrowserJS, Exports: []framehost.ExportDeclaration{
						{Name: "preview", Contract: e.first.Ref()}, {Name: "theme", Contract: e.second.Ref()}, {Name: "guarded", Contract: point.Ref()},
					},
				}}},
			})
			testcheck.NoError(t, err)
			plan, activated := e.beginActivation("publisher")
			report := e.readyReport(plan)
			for index, contribution := range report.Objects {
				if contribution.Object.Export.Contract == point.Ref() {
					report.Objects[index].MetadataJSON = `"Original"`
				}
			}
			ctx, cancel := context.WithCancel(e.ctx)
			defer cancel()
			cause := framehost.ErrRecoveryRequired
			readyMetadataBoundary = func() { e.host.Admission().RequireRecovery(cause) }
			if boundary.cancelRequest {
				cause = context.Canceled
				readyMetadataBoundary = cancel
			}
			result, err := e.bridge.Ready(ctx, e.credentials.Token, report)
			readyMetadataBoundary = nil
			if !errors.Is(err, cause) || result.Decision == browser.Accepted {
				t.Fatalf("metadata preparation advanced Ready after %s: result=%+v, error=%v", boundary.name, result, err)
			}
			testcheck.NoError(t, e.host.Admission().Recover(e.ctx, func(context.Context) error { return nil }))
			if result, err := e.bridge.Ready(e.ctx, e.credentials.Token, report); err != nil || result.Decision != browser.Accepted {
				t.Fatalf("original report did not resume: result=%+v, error=%v", result, err)
			}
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
	service, err := framehost.NewPortableContract[browser.Object]("1", capability)
	testcheck.NoError(t, err)
	point, err := framehost.NewPortablePoint[foldedMetadata]("test.precise-metadata", "1", []byte(`{"type":"string"}`), service)
	testcheck.NoError(t, err)
	testcheck.NoError(t, e.host.Register(service, point))
	e.plugin, err = framehost.Define(framehost.Definition{
		Revision: value.Hash([]byte("precise-metadata")),
		Units: []framehost.Unit{{Declaration: framehost.UnitDeclaration{
			ID: "view", Profile: framehost.BrowserJS, Exports: []framehost.ExportDeclaration{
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
	for index, contribution := range report.Objects {
		if contribution.Object.Export.Contract == point.Ref() {
			report.Objects[index].MetadataJSON = originalMetadata
		}
	}
	if result, err := e.bridge.Ready(e.ctx, e.credentials.Token, report); err != nil || result.Decision != browser.Accepted {
		t.Fatalf("Ready: %+v, %v", result, err)
	}
	testcheck.NoError(t, <-activated)
	request := browser.PublicationRequest{
		OperationID: "precise-dynamic", Authority: plan.Authority, Realm: plan.Realm, Execution: plan.Execution,
		Object: browser.ObjectRef{ObjectID: "precise-object", Export: browser.LocalExport{
			InstanceID: plan.Execution.ID, Name: "dynamic", Contract: point.Ref(),
		}},
		MetadataJSON: originalMetadata,
	}
	if result, err := e.bridge.Publish(e.ctx, e.credentials.Token, request); err != nil || result.Decision != browser.Accepted {
		t.Fatalf("Publish: %+v, %v", result, err)
	}
	snapshot, err := e.host.Snapshot(e.ctx, point.Ref())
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
	service, err := framehost.NewContract[browser.Object]("test.optional", "1")
	testcheck.NoError(t, err)
	testcheck.NoError(t, e.host.Register(service))
	e.plugin, err = framehost.Define(framehost.Definition{
		Revision: value.Hash([]byte("optional-consumer")),
		Units: []framehost.Unit{{Declaration: framehost.UnitDeclaration{
			ID: "view", Profile: framehost.BrowserJS,
			Exports: []framehost.ExportDeclaration{{Name: "preview", Contract: e.first.Ref()}},
			Imports: []framehost.ImportDeclaration{{Slot: "files", Contract: service.Ref(), Optional: true}},
		}}},
	})
	testcheck.NoError(t, err)
	plan, done := e.pendingUnit("consumer")
	imports := plan.Unit.Imports
	if len(imports) != 1 {
		t.Fatalf("polled imports: %+v", imports)
	}
	slot := imports[0]
	if slot.Slot != "files" || slot.Absent == nil || *slot.Absent != service.Ref() || slot.Local != nil || slot.Remote != nil {
		t.Fatalf("approved absence: %+v", slot)
	}
	imports[0].Slot = "mutated-slot"
	slot.Absent.Name = "mutated-contract"
	plan.Unit.Exports[0].Name = "mutated-export"
	polled, err := e.bridge.Poll(e.ctx, e.credentials.Token, browser.PollRequest{})
	testcheck.NoError(t, err)
	if len(polled.Plans) != 1 {
		t.Fatalf("pending plan disappeared after mutation: %+v", polled)
	}
	original := polled.Plans[0]
	if got := original.Unit.Imports[0]; got.Absent == nil || *got.Absent != service.Ref() || got.Slot != "files" {
		t.Fatalf("caller changed the Bridge's original import: %+v", got)
	}
	testcheck.Equal(t, original.Unit.Exports[0].Name, "preview", "caller changed the Bridge's original export")
	e.admit(original)
	result, err := e.bridge.Ready(e.ctx, e.credentials.Token, e.readyReport(original))
	testcheck.NoError(t, err)
	testcheck.Equal(t, result.Decision, browser.Accepted, "the original plan was not ready")
	testcheck.NoError(t, <-done)
}

func TestBridgeFreshPlanPreservesPreparationPremises(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "store.db"), true)
	optional, err := framehost.NewContract[browser.Object]("test.optional", "1")
	testcheck.NoError(t, err)
	testcheck.NoError(t, e.host.Register(optional))
	consumer, err := framehost.Define(framehost.Definition{Revision: value.Hash([]byte("optional-browser")), Units: []framehost.Unit{{Declaration: framehost.UnitDeclaration{
		ID: "view", Profile: framehost.BrowserJS,
		Exports: []framehost.ExportDeclaration{{Name: "preview", Contract: e.first.Ref()}},
		Imports: []framehost.ImportDeclaration{{Slot: "optional", Contract: optional.Ref(), Optional: true}},
	}}}})
	testcheck.NoError(t, err)
	_, err = e.host.Install(e.ctx, framehost.InstallationConfig{ID: "consumer", Plugin: consumer, Enabled: true})
	testcheck.NoError(t, err)
	e.credentials, err = e.bridge.OpenRealm(e.ctx, "prepared-realm", "0123456789abcdef0123456789abcdef")
	testcheck.NoError(t, err)
	root := framehost.ExportRef{InstallationID: "consumer", Release: consumer.Revision(), UnitID: "view", Export: "preview", Contract: e.first.Ref()}
	plan, err := e.host.PlanWith(e.ctx, e.credentials.Realm, nil, root)
	testcheck.NoError(t, err)
	provider, err := framehost.Define(framehost.Definition{Revision: value.Hash([]byte("late-provider")), Units: []framehost.Unit{{Declaration: framehost.UnitDeclaration{ID: "provider", Profile: framehost.BrowserJS, Exports: []framehost.ExportDeclaration{{Name: "optional", Contract: optional.Ref()}}}}}})
	testcheck.NoError(t, err)
	_, err = e.host.Install(e.ctx, framehost.InstallationConfig{ID: "late", Plugin: provider, Enabled: true})
	testcheck.NoError(t, err)
	_, err = e.bridge.AcquirePlan(e.ctx, e.credentials.Token, "prepared-use", plan, "")
	testcheck.ErrorIs(t, err, framehost.ErrStaleBinding, "browser adapter converted a fresh plan into a restored binding")
	attempts, err := e.store.Attempts(e.ctx)
	if err != nil || len(attempts) != 0 {
		t.Fatalf("stale browser plan created an execution: %+v, %v", attempts, err)
	}
}

func TestBridgeAcquiresDeclarationPlanInItsOriginalRealm(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "store.db"), true)
	execution := e.start("component")
	root := framehost.ExportRef{InstallationID: "component", Release: e.plugin.Revision(), UnitID: "view", Export: "preview", Contract: e.first.Ref()}
	plan, err := e.host.PlanWith(e.ctx, e.credentials.Realm, nil, root)
	testcheck.NoError(t, err)
	grant, err := e.bridge.AcquirePlan(e.ctx, e.credentials.Token, "component-use", plan, "")
	testcheck.NoError(t, err)
	repeated, err := e.bridge.AcquirePlan(e.ctx, e.credentials.Token, "component-use", plan, "")
	if err != nil || repeated.ID != grant.ID || grant.Execution != execution.Execution || len(grant.Objects) != 1 {
		t.Fatalf("original plan lost its execution or repeated its grant: %+v, %+v, %v", grant, repeated, err)
	}
	_, err = e.bridge.Prove(e.ctx, e.credentials.Token, useProof(execution, grant))
	testcheck.NoError(t, err)
}

func TestActivateUnitOnlyDispatchesIntoTheAuthenticatedRealm(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "store.db"), true)
	original := e.start("component")
	root := original.Unit.Source
	if got, err := e.bridge.ActivateUnit(e.ctx, e.credentials.Token, root); err != nil || got != original.Execution {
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
	if err != nil || len(poll.Plans) != 1 || poll.Plans[0].Realm != other.Realm || poll.Plans[0].Execution == original.Execution {
		t.Fatalf("activation crossed Realms: %+v %v", poll, err)
	}
	testcheck.NoError(t, e.bridge.SealRealm(e.ctx, other.Token))
	testcheck.Error(t, <-done, "sealed activation handed off an execution")
	for _, token := range []string{"invalid", other.Token} {
		if got, err := e.bridge.ActivateUnit(e.ctx, token, root); !errors.Is(err, framehost.ErrFenced) || got != (browser.Execution{}) {
			t.Fatalf("invalid credential activated a unit: %+v %v", got, err)
		}
	}
}

func TestBrowserActivationRefusesNativeRootBeforeSetup(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "store.db"), true)
	var called atomic.Bool
	plugin, err := framehost.Define(framehost.Definition{Revision: value.Hash([]byte("native")), Units: []framehost.Unit{{
		Declaration: framehost.UnitDeclaration{ID: "native", Profile: framehost.NativeGo, Exports: []framehost.ExportDeclaration{{Name: "preview", Contract: e.first.Ref()}}},
		Setup: func(context.Context, framehost.Setup) ([]framehost.ExportValue, error) {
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
	plan, err := e.host.PlanWith(e.ctx, credentials.Realm, nil, root.Export("preview", e.first.Ref()))
	testcheck.NoError(t, err)
	_, err = e.bridge.AcquirePlan(e.ctx, credentials.Token, "native-grant", plan, "")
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
	result, err := e.bridge.Ready(cancelled, e.credentials.Token, report)
	if !errors.Is(err, context.Canceled) || result.Decision == browser.Rejected {
		t.Fatalf("cancelled validation became a terminal Ready decision: %+v %v", result, err)
	}
	e.host.Admission().RequireRecovery(errors.New("interrupted storage acknowledgement"))
	result, err = e.bridge.Ready(e.ctx, e.credentials.Token, report)
	testcheck.NoError(t, e.host.Admission().Recover(e.ctx, func(context.Context) error { return nil }))
	if !errors.Is(err, framehost.ErrRecoveryRequired) || result.Decision == browser.Rejected {
		t.Fatalf("temporary recovery failure became a terminal Ready decision: %+v %v", result, err)
	}
	if result, err = e.bridge.Ready(e.ctx, e.credentials.Token, report); err != nil || result.Decision != browser.Accepted {
		t.Fatalf("original Ready report did not recover: %+v %v", result, err)
	}
	testcheck.NoError(t, <-activated)
}

func TestPublicationRefusalRemainsObservableAfterAdmissionRecovers(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "store.db"), true)
	plan := e.start("publisher")
	request := browser.PublicationRequest{
		OperationID: "dynamic", Authority: plan.Authority, Realm: plan.Realm, Execution: plan.Execution,
		Object: browser.ObjectRef{ObjectID: "dynamic-object", Export: browser.LocalExport{
			InstanceID: plan.Execution.ID, Name: "dynamic", Contract: e.first.Ref(),
		}},
		MetadataJSON: `{"label":"dynamic"}`,
	}
	e.host.Admission().RequireRecovery(errors.New("interrupted storage acknowledgement"))
	first, err := e.bridge.Publish(e.ctx, e.credentials.Token, request)
	if err != nil || first.Decision != browser.Rejected {
		t.Fatalf("known non-publication became uncertain: %+v %v", first, err)
	}
	testcheck.NoError(t, e.host.Admission().Recover(e.ctx, func(context.Context) error { return nil }))
	withdrawn, err := e.bridge.Withdraw(e.ctx, e.credentials.Token, browser.Withdrawal{Authority: plan.Authority, OperationID: request.OperationID})
	if err != nil || withdrawn.Decision != browser.Rejected || withdrawn.Problem != first.Problem {
		t.Fatalf("withdrawal lost the original publication refusal: %+v, %v", withdrawn, err)
	}
	observed, err := e.bridge.Publication(e.ctx, e.credentials.Token, request.OperationID)
	if err != nil || observed.Decision != browser.Rejected {
		t.Fatalf("healthy observation lost the refusal: %+v %v", observed, err)
	}
	retried, err := e.bridge.Publish(e.ctx, e.credentials.Token, request)
	if err != nil || retried.Decision != browser.Rejected {
		t.Fatalf("original identity did not preserve its refusal: %+v %v", retried, err)
	}
	_, err = e.host.Publication(plan.Execution.ID, request.OperationID)
	testcheck.ErrorIs(t, err, framehost.ErrUnavailable, "refused publication changed the catalog")
	request.OperationID = "new-intent"
	if result, err := e.bridge.Publish(e.ctx, e.credentials.Token, request); err != nil || result.Decision != browser.Accepted {
		t.Fatalf("new publication after recovery: %+v %v", result, err)
	}
}

func TestWithdrawalRetriesTheOriginalPublicationAfterCancellation(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "store.db"), true)
	plan := e.start("publisher")
	request := browser.PublicationRequest{
		OperationID: strings.Repeat("<", frame.MaxNameBytes), Authority: plan.Authority, Realm: plan.Realm, Execution: plan.Execution,
		Object: browser.ObjectRef{ObjectID: "dynamic-object", Export: browser.LocalExport{
			InstanceID: plan.Execution.ID, Name: "dynamic", Contract: e.first.Ref(),
		}},
		MetadataJSON: `{"label":"dynamic"}`,
	}
	withdrawal := browser.Withdrawal{Authority: plan.Authority, OperationID: request.OperationID}
	if result, err := e.bridge.Withdraw(e.ctx, e.credentials.Token, withdrawal); err != nil || result.Decision != browser.Unknown {
		t.Fatalf("withdrawal before publication: %+v, %v", result, err)
	}
	published, err := e.bridge.Publish(e.ctx, e.credentials.Token, request)
	if err != nil || published.Decision != browser.Accepted {
		t.Fatalf("publish: %+v %v", published, err)
	}
	foreign, err := e.bridge.OpenRealm(e.ctx, "foreign", "0123456789abcdef0123456789abcdef")
	testcheck.NoError(t, err)
	_, err = e.bridge.Withdraw(e.ctx, foreign.Token, withdrawal)
	testcheck.ErrorIs(t, err, framehost.ErrFenced, "another realm withdrew the publication")
	cancelled, cancel := context.WithCancel(e.ctx)
	cancel()
	if result, err := e.bridge.Withdraw(cancelled, e.credentials.Token, withdrawal); err != nil || result.Decision != browser.Rejected {
		t.Fatalf("cancelled withdrawal became uncertain: %+v %v", result, err)
	}
	_, err = e.host.Publication(plan.Execution.ID, request.OperationID)
	testcheck.ErrorIs(t, err, nil, "cancelled withdrawal removed the publication")
	for range 2 {
		if result, err := e.bridge.Withdraw(e.ctx, e.credentials.Token, withdrawal); err != nil || result.Decision != browser.Accepted {
			t.Fatalf("original publication did not converge after cancellation: %+v %v", result, err)
		}
	}
	_, err = e.host.Publication(plan.Execution.ID, request.OperationID)
	testcheck.ErrorIs(t, err, framehost.ErrUnavailable, "acknowledged withdrawal left the publication visible")
	proof := executionProof(plan)
	proof.ScopeKind, proof.PublicationOperationID, proof.CloseID = browser.PublicationScope, request.OperationID, "publication-close"
	for range 2 {
		if ack, err := e.bridge.Prove(e.ctx, e.credentials.Token, proof); err != nil || ack.CloseID != proof.CloseID {
			t.Fatalf("proof for a maximum-length publication operation: %+v, %v", ack, err)
		}
	}
	request.OperationID = "replacement"
	if next, err := e.bridge.Publish(e.ctx, e.credentials.Token, request); err != nil || next.Decision != browser.Accepted {
		t.Fatalf("new publication: %+v, %v", next, err)
	}
	_, err = e.bridge.Withdraw(e.ctx, e.credentials.Token, withdrawal)
	testcheck.NoError(t, err)
	_, err = e.host.Publication(plan.Execution.ID, request.OperationID)
	testcheck.ErrorIs(t, err, nil, "old withdrawal removed the replacement")
}
