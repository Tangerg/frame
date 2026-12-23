package browser_test

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/runtime/browser"
	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/sdk/go"
	"github.com/Tangerg/frame/sdk/go/value"
)

func (e *bridgeEnvironment) snapshot(points ...frame.ContractRef) browser.Snapshot {
	e.t.Helper()
	snapshot, err := e.bridge.Snapshot(e.ctx, e.credentials.Token, points)
	testcheck.NoError(e.t, err)
	return snapshot
}

func (e *bridgeEnvironment) published(point frame.ContractRef, export string) bool {
	e.t.Helper()
	snapshot, err := e.host.SnapshotIn(e.ctx, e.credentials.Realm, point)
	testcheck.NoError(e.t, err)
	members, err := snapshot.Candidates(point)
	testcheck.NoError(e.t, err)
	return slices.ContainsFunc(members, func(member framehost.CandidateRef) bool { return member.Source().Export == export })
}

func TestSnapshotReadsConfiguredPointsForALiveRealm(t *testing.T) {
	e := openConfiguredBridge(t, filepath.Join(t.TempDir(), "store.db"), true, func(config *browser.BridgeConfig) {
		config.Points = config.Points[:1]
	})
	plan := e.start("view")
	snapshot := e.snapshot(e.first.Ref())
	if len(snapshot.Reads) != 1 || snapshot.Reads[0].Point != e.first.Ref() || len(snapshot.Candidates) != 1 || snapshot.Candidates[0].Source.UnitRef != plan.Unit.Source {
		t.Fatalf("snapshot = %+v", snapshot)
	}
	_, err := e.bridge.Snapshot(e.ctx, e.credentials.Token, []frame.ContractRef{e.first.Ref(), e.second.Ref()})
	testcheck.ErrorIs(t, err, frame.ErrContractMismatch, "Realm read a Point the application did not configure")
	_, err = e.bridge.Snapshot(e.ctx, e.credentials.Token, []frame.ContractRef{e.first.Ref(), e.first.Ref()})
	testcheck.ErrorIs(t, err, frame.ErrInvalid, "one snapshot read a Point twice")
	testcheck.NoError(t, e.bridge.SealRealm(e.ctx, e.credentials.Token))
	_, err = e.bridge.Snapshot(e.ctx, e.credentials.Token, []frame.ContractRef{e.first.Ref()})
	testcheck.ErrorIs(t, err, framehost.ErrFenced, "sealed Realm kept choosing")
}

func TestAcquisitionRefusesAChoiceAfterAnyOfItsReadsMoved(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "store.db"), true)
	plan := e.start("view")
	request := e.selectionRequest(plan, "moved")
	request.Selections = request.Selections[:1]
	unselected := request.Reads[1].Point
	published, err := e.bridge.Publish(e.ctx, e.credentials.Token, browser.PublicationRequest{
		OperationID: "dynamic", Authority: plan.Authority, Realm: plan.Realm, Execution: plan.Execution,
		Object:       browser.ObjectRef{ObjectID: "dynamic-object", Export: browser.LocalExport{InstanceID: plan.Execution.ID, Name: "dynamic", Contract: unselected}},
		MetadataJSON: `{"label":"dynamic"}`,
	})
	if err != nil || published.Decision != browser.Accepted {
		t.Fatalf("publish: %+v %v", published, err)
	}
	for range 2 {
		_, err := e.bridge.Acquire(e.ctx, e.credentials.Token, request)
		testcheck.ErrorIs(t, err, framehost.ErrStaleBinding, "choice outlived the members it was made from")
	}
	uses, err := e.store.Uses(e.ctx)
	if err != nil || len(uses) != 0 {
		t.Fatalf("stale choice created durable approval: %+v %v", uses, err)
	}
}

func TestAcquisitionSelectsPublishedMembersWithoutConsumingTheSnapshot(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "store.db"), true)
	plan := e.start("view")
	forged := e.selectionRequest(plan, "forged")
	original := forged.Selections[0].PublicationIDs
	forged.Selections[0].PublicationIDs = []string{"never-published"}
	for range 2 {
		_, err := e.bridge.Acquire(e.ctx, e.credentials.Token, forged)
		testcheck.ErrorIs(t, err, framehost.ErrStaleBinding, "original refusal was not preserved")
	}
	forged.Selections[0].PublicationIDs = original
	for _, operation := range []string{"first", "second"} {
		forged.OperationID = operation
		_, err := e.bridge.Acquire(e.ctx, e.credentials.Token, forged)
		testcheck.ErrorIs(t, err, nil, "another acquisition consumed the snapshot")
	}
}

func TestBridgeRealmSealingRetainsAcquiredUseUntilOriginalProof(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "store.db"), true)
	plan := e.start("sealed")
	_, grant := e.acquire(plan, "original-acquire")
	testcheck.NoError(t, e.bridge.SealRealm(e.ctx, e.credentials.Token))
	uses, err := e.store.Uses(e.ctx)
	if err != nil || len(uses) != 1 || uses[0].Released() {
		t.Fatalf("Realm sealing replaced the original release proof: %+v %v", uses, err)
	}
	proof := useExit(grant)
	for range 2 {
		if err := e.bridge.Prove(e.ctx, e.credentials.Token, proof); err != nil {
			t.Fatalf("sealed Realm lost original Use proof: %v", err)
		}
	}
	uses, err = e.store.Uses(e.ctx)
	if err != nil || len(uses) != 1 || !uses[0].Released() {
		t.Fatalf("original proof did not release the acquired Use: %+v %v", uses, err)
	}
}

type countedMetadata struct{ encodes *atomic.Int32 }

func (m countedMetadata) MarshalJSON() ([]byte, error) {
	if n := m.encodes.Add(1); n != 1 {
		return nil, fmt.Errorf("metadata encoded %d times", n)
	}
	return []byte(`"original"`), nil
}

type snapshotMetadataDriver struct {
	point    frame.ContractRef
	metadata countedMetadata
}

func (snapshotMetadataDriver) Profile() frame.Profile { return "snapshot-metadata" }
func (snapshotMetadataDriver) RealmBound() bool       { return true }
func (d snapshotMetadataDriver) Prepare(context.Context, framehost.Setup) ([]frame.ExportValue, error) {
	return []frame.ExportValue{{Name: "metadata", Contract: d.point, Metadata: d.metadata, Value: "content"}}, nil
}

func TestSnapshotsReadTheOriginalEncodedPublication(t *testing.T) {
	point, err := frame.NewPoint[string, string]("test.snapshot-metadata", "1")
	testcheck.NoError(t, err)
	e := openConfiguredBridge(t, filepath.Join(t.TempDir(), "state.sqlite"), true, func(config *browser.BridgeConfig) {
		config.Points = append(config.Points, point.Ref())
	})
	testcheck.NoError(t, e.host.Register(point))
	var encodes atomic.Int32
	driver := snapshotMetadataDriver{point.Ref(), countedMetadata{&encodes}}
	testcheck.NoError(t, e.host.RegisterDriver(driver))
	unit := frame.UnitDeclaration{
		ID: "metadata", Profile: driver.Profile(),
		Exports: []frame.ExportDeclaration{{Name: "metadata", Contract: point.Ref()}},
	}
	plugin, err := frame.Define(frame.Definition{
		Revision: value.Hash([]byte("snapshot-metadata")), Units: []frame.Unit{{Declaration: unit}},
	})
	testcheck.NoError(t, err)
	_, err = e.host.Install(e.ctx, framehost.InstallationConfig{ID: "metadata", Plugin: plugin, Enabled: true})
	testcheck.NoError(t, err)
	e.credentials, err = e.bridge.OpenRealm(e.ctx, "open", "0123456789abcdef0123456789abcdef")
	testcheck.NoError(t, err)
	root := frame.ExportRef{InstallationID: "metadata", Release: plugin.Revision(), UnitID: "metadata", Export: "metadata", Contract: point.Ref()}
	_, err = e.host.ActivateIn(e.ctx, e.credentials.Realm, root)
	testcheck.NoError(t, err)
	for range 2 {
		snapshot := e.snapshot(point.Ref())
		if len(snapshot.Candidates) != 1 || snapshot.Candidates[0].MetadataJSON != `"original"` {
			t.Fatalf("snapshot: %+v", snapshot)
		}
	}
	testcheck.Equal(t, encodes.Load(), 1, "publication encodings")
}
