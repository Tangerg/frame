package browser_test

import (
	"context"
	"fmt"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/Tangerg/frame/sdk/go/browser"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	"github.com/Tangerg/frame/sdk/go/value"
)

type countedMetadata struct{ encodes *atomic.Int32 }

func (m countedMetadata) MarshalJSON() ([]byte, error) {
	if n := m.encodes.Add(1); n != 1 {
		return nil, fmt.Errorf("metadata encoded %d times", n)
	}
	return []byte(`"original"`), nil
}

type snapshotMetadataDriver struct {
	point    framehost.ContractRef
	metadata countedMetadata
}

func (snapshotMetadataDriver) Profile() framehost.Profile { return "snapshot-metadata" }
func (snapshotMetadataDriver) RealmBound() bool           { return true }
func (d snapshotMetadataDriver) Prepare(context.Context, framehost.Setup) ([]framehost.ExportValue, error) {
	return []framehost.ExportValue{{Name: "metadata", Contract: d.point, Metadata: d.metadata, Value: "content"}}, nil
}

func TestSnapshotsReadTheOriginalEncodedPublication(t *testing.T) {
	point, err := framehost.NewPoint[string, string]("test.snapshot-metadata", "1")
	if err != nil {
		t.Fatal(err)
	}
	e := openConfiguredBridge(t, filepath.Join(t.TempDir(), "state.sqlite"), true, func(config *browser.BridgeConfig) {
		config.Points = append(config.Points, point.Ref())
		config.MaxPending = 1
	})
	if err := e.host.Register(point); err != nil {
		t.Fatal(err)
	}
	var encodes atomic.Int32
	driver := snapshotMetadataDriver{point.Ref(), countedMetadata{&encodes}}
	if err := e.host.RegisterDriver(driver); err != nil {
		t.Fatal(err)
	}
	unit := framehost.UnitDeclaration{
		ID: "metadata", Profile: driver.Profile(),
		Exports: []framehost.ExportDeclaration{{Name: "metadata", Contract: point.Ref()}},
	}
	plugin, err := framehost.Define(framehost.Definition{
		Revision: value.Hash([]byte("snapshot-metadata")), Units: []framehost.Unit{{Declaration: unit}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.host.Install(e.ctx, framehost.InstallationConfig{ID: "metadata", Plugin: plugin, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	e.credentials, err = e.bridge.OpenRealm(e.ctx, "open", "0123456789abcdef0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	root := framehost.ExportRef{InstallationID: "metadata", Release: plugin.Revision(), UnitID: "metadata", Export: "metadata", Contract: point.Ref()}
	if _, err := e.host.ActivateIn(e.ctx, e.credentials.Realm.HostRealm(), root); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"first", "second"} {
		request := snapshotRequest(point.Ref().Name)
		request.OperationID = id
		for range 2 {
			snapshot, err := e.bridge.Snapshot(e.ctx, e.credentials.Token, request)
			if err != nil || len(snapshot.Points) != 1 || len(snapshot.Points[0].Candidates) != 1 || snapshot.Points[0].Candidates[0].MetadataJSON != `"original"` {
				t.Fatalf("snapshot %s: %+v, %v", id, snapshot, err)
			}
		}
		if err := e.bridge.CloseSnapshot(e.ctx, e.credentials.Token, id); err != nil {
			t.Fatal(err)
		}
	}
	if n := encodes.Load(); n != 1 {
		t.Fatalf("publication encoded %d times", n)
	}
}
