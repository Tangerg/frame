package distribution

import (
	"bytes"
	"context"
	"errors"
	"testing"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	"github.com/Tangerg/frame/sdk/go/value"
)

type resourceCapacityDriver struct{ ResourceDriver }

func (d resourceCapacityDriver) Prepare(ctx context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
	for {
		_, err := setup.Cleanup("occupied", func() error { return nil })
		if errors.Is(err, frame.ErrCapacity) {
			break
		}
		if err != nil {
			return nil, err
		}
	}
	return d.ResourceDriver.Prepare(ctx, setup)
}

func TestResourceDriverReservesCleanupBeforeOpeningContent(t *testing.T) {
	ctx := t.Context()
	_, _, archive, _ := packageFixture(t)
	store := storeFixture(t, nil)
	lease := importArchive(t, store, archive)
	defer lease.Close()
	driver, err := NewResourceDriver(store)
	testcheck.NoError(t, err)
	host, err := framehost.New(ctx, framehost.Config{Authority: store.admission, Drivers: []framehost.Driver{resourceCapacityDriver{driver}}})
	testcheck.NoError(t, err)
	t.Cleanup(func() {
		if _, err := host.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	record, err := lease.Install(ctx, host, Installation{ID: "theme", Enabled: true})
	testcheck.NoError(t, err)
	testcheck.NoError(t, lease.Close())
	plan, err := host.PlanUnit(ctx, "", framehost.UnitRef{InstallationID: record.ID, Release: record.Release, UnitID: "theme"}, nil)
	testcheck.NoError(t, err)
	testcheck.NoError(t, store.Close(ctx))
	if _, err := host.ActivatePlan(ctx, "", plan); !errors.Is(err, frame.ErrCapacity) {
		t.Fatalf("content was opened before release capacity was reserved: %v", err)
	}
}

func TestStaticPointPublishesItsArchivedExportMetadata(t *testing.T) {
	ctx := t.Context()
	point, err := framehost.NewPoint[value.JSON, *Resources]("theme.options", "1")
	testcheck.NoError(t, err)
	metadata, err := value.ParseJSON([]byte(`{"count":9007199254740993}`))
	testcheck.NoError(t, err)
	source, manifest, _, _ := packageFixture(t)
	manifest.Units[0].Exports = []Export{{ExportDeclaration: framehost.ExportDeclaration{Name: "theme", Contract: point.Ref()}, Metadata: metadata}}
	var archive bytes.Buffer
	if _, err := Build(ctx, source, manifest, &archive); err != nil {
		t.Fatal(err)
	}
	store := storeFixture(t, nil)
	lease := importArchive(t, store, archive.Bytes())
	defer lease.Close()
	driver, err := NewResourceDriver(store)
	testcheck.NoError(t, err)
	host, err := framehost.New(ctx, framehost.Config{Authority: store.admission, Drivers: []framehost.Driver{driver}})
	testcheck.NoError(t, err)
	t.Cleanup(func() {
		if _, err := host.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	testcheck.NoError(t, host.Register(point))
	record, err := lease.Install(ctx, host, Installation{ID: "colors", Enabled: true})
	testcheck.NoError(t, err)
	root := framehost.UnitRef{ReleaseRef: framehost.ReleaseRef{InstallationID: record.ID, Release: record.Release}, UnitID: "theme"}.Export("theme", point.Ref())
	if _, err := host.Activate(ctx, root); err != nil {
		t.Fatal(err)
	}
	snapshot, err := host.Snapshot(ctx, point.Ref())
	testcheck.NoError(t, err)
	candidates, err := framehost.Candidates(snapshot, point)
	if err != nil || len(candidates) != 1 || candidates[0].Source() != root || candidates[0].Metadata != metadata {
		t.Fatalf("archived point changed at publication: %+v %v", candidates, err)
	}
}
