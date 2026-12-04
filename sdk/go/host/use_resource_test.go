package host_test

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go"
	framehost "github.com/Tangerg/frame/sdk/go/host"
)

func TestHostOwnedUseConsumesOneResource(t *testing.T) {
	ctx := testContext(t)
	lifetime, err := frame.NewLifetimeWithLimits(t.Context(), frame.LifetimeLimits{MaxResources: 2})
	testcheck.NoError(t, err)
	host := testHost(t, framehost.Config{Lifetime: lifetime})
	var cleanups atomic.Int32
	plugin := installNative(t, host, "worker", framehost.Unit{
		Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo},
		Setup: func(_ context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
			_, err := setup.Cleanup("worker", func() error { cleanups.Add(1); return nil })
			return nil, err
		},
	})
	grant, err := host.Admission().OpenScope(ctx, "caller")
	testcheck.NoError(t, err)
	use, err := host.AcquireUnit(ctx, "", framehost.UnitRef{InstallationID: "worker", Release: plugin.Revision(), UnitID: "main"}, framehost.UseConfig{Owner: lifetime, Scope: grant})
	if err != nil {
		t.Fatalf("one instance and its host-owned use exceeded two resources: %v", err)
	}
	if outcome, err := use.Close(ctx); err != nil || !outcome.Released {
		t.Fatalf("host-owned use did not release: %+v, %v", outcome, err)
	}
	testcheck.NoError(t, host.Retire(ctx, "worker"))
	testcheck.NoError(t, host.WaitRetired(ctx, "worker"))
	if cleanups.Load() != 1 {
		t.Fatalf("original instance closed %d times", cleanups.Load())
	}
}
