package host_test

import (
	"context"
	"runtime"
	"testing"
	"weak"

	"github.com/Tangerg/frame/internal/testcheck"
	framehost "github.com/Tangerg/frame/sdk/go/host"
)

func TestWithdrawnPayloadsLiveOnlyThroughTheirAcceptedUse(t *testing.T) {
	ctx := testContext(t)
	host := testHost(t, framehost.Config{})
	point, err := framehost.NewPoint[string, *retainedPayload]("test.retention", "1")
	testcheck.NoError(t, err)
	testcheck.NoError(t, host.Register(point))
	refs := make(map[string]weak.Pointer[retainedPayload])
	offer := func(name string) framehost.ExportValue {
		payload := new(retainedPayload)
		refs[name] = weak.Make(payload)
		return framehost.Offer(name, point).Value(name, payload)
	}
	plugin := installNative(t, host, "publisher", framehost.Unit{
		Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo, Exports: []framehost.ExportDeclaration{{Name: "initial", Contract: point.Ref()}}},
		Setup: func(context.Context, framehost.Setup) ([]framehost.ExportValue, error) {
			return []framehost.ExportValue{offer("initial")}, nil
		},
	})
	owner, scope := ownerAndScope(t, host)
	running, err := host.StartUnit(ctx, scope, framehost.UnitRef{InstallationID: "publisher", Release: plugin.Revision(), UnitID: "main"})
	testcheck.NoError(t, err)
	t.Cleanup(func() {
		if err := running.Stop(testContext(t)); err != nil {
			t.Error(err)
		}
	})
	if _, err := host.Publish(ctx, "publish", preparePublication(t, host, running.ID(), offer("dynamic"))); err != nil {
		t.Fatal(err)
	}
	snapshot, err := host.Snapshot(ctx, point.Ref())
	testcheck.NoError(t, err)
	candidates, err := framehost.Candidates(snapshot, point)
	if err != nil || len(candidates) != 2 {
		t.Fatalf("original candidates: %v, %v", candidates, err)
	}
	selection, err := framehost.Select(snapshot, point, "all", candidates...)
	testcheck.NoError(t, err)
	plan, err := framehost.Capture(snapshot, selection.Ref())
	testcheck.NoError(t, err)
	use, err := host.Acquire(ctx, plan, framehost.UseConfig{Owner: owner, Scope: scope})
	testcheck.NoError(t, err)
	for _, candidate := range candidates {
		testcheck.NoError(t, host.Withdraw(ctx, candidate.ID()))
	}
	runtime.GC()
	testcheck.NoError(t, framehost.Borrow(ctx, use, selection, func(_ context.Context, values []*retainedPayload) error {
		for index, value := range values {
			if value == nil || value != refs[candidates[index].Metadata].Value() {
				t.Fatal("withdrawal replaced a borrowed object")
			}
		}
		return nil
	}))
	if result, err := use.Close(ctx); err != nil || !result.Released {
		t.Fatalf("original Use: %+v, %v", result, err)
	}
	for name, ref := range refs {
		t.Run(name, func(t *testing.T) { awaitCollected(t, ref) })
	}
	runtime.KeepAlive(host)
}
