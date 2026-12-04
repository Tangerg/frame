package browser_test

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/Tangerg/frame/sdk/go/browser"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	"github.com/Tangerg/frame/sdk/go/sqlite"
)

func TestReadyBelongsToTheOriginalRuntimeAdmission(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "store.db"), true)
	plan, activated := pendingBrowserPlan(e, "pending-runtime")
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
	if err := <-activated; err != nil {
		t.Fatal(err)
	}
	report.OperationID = "replacement-ready"
	if _, err := e.bridge.Ready(e.ctx, e.credentials.Token, report); !errors.Is(err, sqlite.ErrConflict) {
		t.Fatalf("another Ready identity replaced the original result: %v", err)
	}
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
			if err := <-activated; err != nil {
				t.Fatal(err)
			}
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
	if err := <-activated; err != nil {
		t.Fatal(err)
	}
	point := e.first
	if point.Ref() != extra.Object.Export.Contract {
		point = e.second
	}
	snapshot, err := e.host.SnapshotIn(e.ctx, plan.Realm.HostRealm(), point.Ref())
	if err != nil {
		t.Fatal(err)
	}
	candidates, err := framehost.Candidates(snapshot, point)
	if err != nil {
		t.Fatal(err)
	}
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
			if err := revoke.run(e, plan); err != nil {
				t.Fatal(err)
			}
			for {
				poll, err := e.bridge.Poll(e.ctx, e.credentials.Token, browser.PollRequest{})
				if err != nil {
					t.Fatal(err)
				}
				if len(poll.Fences) != 0 {
					break
				}
				select {
				case <-e.ctx.Done():
					t.Fatal(e.ctx.Err())
				case <-time.After(time.Millisecond):
				}
			}
			for range 2 {
				if result, err := e.bridge.Ready(e.ctx, e.credentials.Token, report); err != nil || result.Decision != browser.Accepted {
					t.Fatalf("retirement replaced the accepted Ready result: %+v, %v", result, err)
				}
			}
			changed := e.readyReport(plan)
			changed.OperationID = "replacement-ready"
			if _, err := e.bridge.Ready(e.ctx, e.credentials.Token, changed); !errors.Is(err, sqlite.ErrConflict) {
				t.Fatalf("retirement permitted Ready relabelling: %v", err)
			}
			changed = e.readyReport(plan)
			changed.Objects[0].MetadataJSON = `{"label":"replacement"}`
			if _, err := e.bridge.Ready(e.ctx, e.credentials.Token, changed); !errors.Is(err, sqlite.ErrConflict) {
				t.Fatalf("retirement permitted another Ready payload: %v", err)
			}
			snapshot, err := e.host.SnapshotIn(e.ctx, plan.Realm.HostRealm(), e.first.Ref())
			if err != nil {
				t.Fatal(err)
			}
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
	if err := e.bridge.SealRealm(e.ctx, e.credentials.Token); err != nil {
		t.Fatal(err)
	}
	if result, err := e.bridge.Ready(e.ctx, e.credentials.Token, e.readyReport(plan)); err != nil || result.Decision != browser.Rejected {
		t.Fatalf("sealed Realm admitted a new Ready report: %+v, %v", result, err)
	}
	if err := <-activated; err == nil {
		t.Fatal("sealed preparation published its exports")
	}
	record, err := e.store.Attempt(e.ctx, plan.Execution.ID)
	if err != nil || record.ExitProven() {
		t.Fatalf("Ready refusal replaced the Runtime's exit obligation: %+v, %v", record, err)
	}
}
