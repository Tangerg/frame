package host_test

import (
	"context"
	"errors"
	"testing"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go"
	framehost "github.com/Tangerg/frame/sdk/go/host"
)

func TestNativeEventRouteIsOwnedByUsesAndCallbackCanReenter(t *testing.T) {
	ctx := testContext(t)
	f := newEventDeliveryFixture[*int](t, framehost.Limits{})
	use := f.acquire(t)
	route := f.route(t, use, use)
	ref := f.event.Ref()
	wrong, err := framehost.NewEvent[string](ref.Name, ref.Version)
	testcheck.NoError(t, err)
	if err := framehost.DeliverEvent(ctx, f.host, route, wrong, "different type", func(context.Context, string) error {
		t.Fatal("unregistered payload reached native receiver")
		return nil
	}); !errors.Is(err, frame.ErrContractMismatch) {
		t.Fatalf("mismatched local event type: %v", err)
	}
	value := 7
	testcheck.NoError(t, framehost.DeliverEvent(ctx, f.host, route, f.event, &value, func(callbackCtx context.Context, payload *int) error {
		if payload != &value {
			t.Fatal("native payload was serialized")
		}
		_, err := f.host.Snapshot(callbackCtx, ref)
		return err
	}))
	work, err := use.Enter(ctx)
	testcheck.NoError(t, err)
	defer work.Finish()
	use.Lifetime().BeginClose(frame.ErrClosed)
	if err := f.host.ValidateEventRoute(ctx, route); !errors.Is(err, frame.ErrClosed) {
		t.Errorf("route validation outlived its original use admission: %v", err)
	}
	work.Finish()
	if _, err := use.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if err := f.host.ValidateEventRoute(ctx, route); !errors.Is(err, frame.ErrClosed) {
		t.Fatalf("route survived its original use: %v", err)
	}
}

func TestWatchOverflowRequiresResnapshot(t *testing.T) {
	ctx := testContext(t)
	host := testHost(t, framehost.Config{Limits: framehost.Limits{WatchBuffer: 1}})
	point, _ := framehost.NewPoint[string, string]("example.watch", "1")
	testcheck.NoError(t, host.Register(point))
	var setup framehost.Setup
	plugin := installNative(t, host, "watch", framehost.Unit{Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo, Exports: []framehost.ExportDeclaration{{Name: "initial", Contract: point.Ref()}}}, Setup: func(_ context.Context, s framehost.Setup) ([]framehost.ExportValue, error) {
		setup = s
		return []framehost.ExportValue{framehost.Offer("initial", point).Value("initial", "initial")}, nil
	}})
	if _, err := host.Activate(ctx, source("watch", plugin, "main", "initial", point.Ref())); err != nil {
		t.Fatal(err)
	}
	initial, watch, err := host.Watch(ctx, point.Ref())
	testcheck.NoError(t, err)
	revision, err := initial.Revision(point.Ref())
	if err != nil || watch.Err() != nil {
		t.Fatalf("opening watch: revision=%d, err=%v, watch=%v", revision, err, watch.Err())
	}
	for _, name := range []string{"one", "two"} {
		if _, err := host.Publish(ctx, name, preparePublication(t, host, setup.InstanceID(), framehost.Offer(name, point).Value(name, name))); err != nil {
			t.Fatal(err)
		}
	}
	if err := watch.Err(); !errors.Is(err, framehost.ErrResyncRequired) {
		t.Fatalf("overflow reason unavailable before draining: %v", err)
	}
	watch.Close()
	if change, open := <-watch.Changes(); !open || change.Contract != point.Ref() || change.Revision != revision+1 {
		t.Fatalf("buffered revision lost on overflow: %+v, open=%v", change, open)
	}
	if _, open := <-watch.Changes(); open {
		t.Fatal("overflow did not close the stream")
	}
	if err := watch.Err(); !errors.Is(err, framehost.ErrResyncRequired) {
		t.Fatalf("revision gap silently dropped: %v", err)
	}
}
