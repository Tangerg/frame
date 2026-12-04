package managed_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Tangerg/frame/sdk/go"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	"github.com/Tangerg/frame/sdk/go/managed"
	"github.com/Tangerg/frame/sdk/go/sqlite"
)

type contentSource func(context.Context, framehost.UnitBinding) (managed.Program, error)

func (s contentSource) Program(ctx context.Context, binding framehost.UnitBinding) (managed.Program, error) {
	return s(ctx, binding)
}

type saturatedProcessDriver struct{ process *managed.Driver }

func (d saturatedProcessDriver) Profile() framehost.Profile { return d.process.Profile() }

func (d saturatedProcessDriver) Prepare(ctx context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
	for ctx.Err() == nil {
		_, err := setup.Cleanup("occupied capacity", func() error { return nil })
		if errors.Is(err, frame.ErrCapacity) {
			return d.process.Prepare(ctx, setup)
		}
		if err != nil {
			return nil, err
		}
	}
	return nil, ctx.Err()
}

func contentHost(t *testing.T, source contentSource, saturated bool) (framehost.Host, framehost.UnitRef) {
	t.Helper()
	gate := framehost.NewAdmission()
	store, err := sqlite.Open(t.Context(), sqlite.Config{Path: filepath.Join(t.TempDir(), "state.sqlite"), Admission: gate})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	host, err := framehost.New(t.Context(), framehost.Config{Authority: store})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, _ = host.Close(ctx)
	})
	processDriver, err := managed.New(managed.Config{
		Supervisor: managed.SupervisorForTest(&exitCapacityRunner{}), Host: host, Source: source,
		CloseTimeout: time.Second, MaxFrameBytes: 4096,
	})
	if err != nil {
		t.Fatal(err)
	}
	var driver framehost.Driver = processDriver
	if saturated {
		driver = saturatedProcessDriver{process: processDriver}
	}
	if err := host.RegisterDriver(driver); err != nil {
		t.Fatal(err)
	}
	unit := installTestUnit(t, t.Context(), host, "provider", framehost.Unit{
		Declaration: framehost.UnitDeclaration{ID: "worker", Profile: framehost.LocalProcess},
	})
	return host, unit
}

func TestContentCapacityIsReservedBeforeSourceAcquisition(t *testing.T) {
	var acquisitions atomic.Int32
	host, unit := contentHost(t, func(context.Context, framehost.UnitBinding) (managed.Program, error) {
		acquisitions.Add(1)
		return managed.Program{}, errors.New("source must not run without ownership capacity")
	}, true)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if _, err := host.ActivateUnit(ctx, "application", unit); !errors.Is(err, frame.ErrCapacity) {
		t.Fatalf("saturated resource admission: %v", err)
	}
	if acquisitions.Load() != 0 {
		t.Fatal("source acquired content before its cleanup capacity was reserved")
	}
}

func TestSourceFailureRetainsItsReturnedContentLease(t *testing.T) {
	file, err := os.CreateTemp(t.TempDir(), "content-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = file.Close() })
	resolutionFailure := errors.New("program resolution failed after content acquisition")
	releaseFailure := errors.New("content lease release temporarily failed")
	var releases atomic.Int32
	host, unit := contentHost(t, func(context.Context, framehost.UnitBinding) (managed.Program, error) {
		return managed.Program{ReleaseContent: func() error {
			releases.Add(1)
			return releaseFailure
		}}, resolutionFailure
	}, false)
	if _, err := host.ActivateUnit(t.Context(), "application", unit); !errors.Is(err, resolutionFailure) {
		t.Fatalf("source failure was lost: %v", err)
	}
	if outcome, err := host.Close(t.Context()); outcome.Released || !errors.Is(err, releaseFailure) {
		t.Fatalf("failed content cleanup lost its owner: %+v %v", outcome, err)
	}
	if _, err := file.Stat(); err != nil {
		t.Fatalf("fixture content closed before release: %v", err)
	}
	if outcome, err := host.Close(t.Context()); outcome.Released || !errors.Is(err, releaseFailure) || releases.Load() != 1 {
		t.Fatalf("repeated wait replaced the original cleanup: %+v releases=%d error=%v", outcome, releases.Load(), err)
	}
}

func TestSourceFailureReleasesReturnedContentExactlyOnce(t *testing.T) {
	failure := errors.New("program resolution failed after acquisition")
	var releases atomic.Int32
	host, unit := contentHost(t, func(context.Context, framehost.UnitBinding) (managed.Program, error) {
		return managed.Program{ReleaseContent: func() error { releases.Add(1); return nil }}, failure
	}, false)
	if _, err := host.ActivateUnit(t.Context(), "application", unit); !errors.Is(err, failure) {
		t.Fatalf("source failure: %v", err)
	}
	if outcome, err := host.Close(t.Context()); !outcome.Released || releases.Load() != 1 {
		t.Fatalf("content release ownership: %+v releases=%d error=%v", outcome, releases.Load(), err)
	}
}

func TestSourceFailureWithoutContentLeavesNoResource(t *testing.T) {
	failure := errors.New("program resolution refused")
	host, unit := contentHost(t, func(context.Context, framehost.UnitBinding) (managed.Program, error) {
		return managed.Program{}, failure
	}, false)
	if _, err := host.ActivateUnit(t.Context(), "application", unit); !errors.Is(err, failure) {
		t.Fatalf("source failure: %v", err)
	}
	if outcome, err := host.Close(t.Context()); !outcome.Released {
		t.Fatalf("empty content reservation retained a resource: %+v %v", outcome, err)
	}
}
