package host_test

import (
	"context"
	"errors"
	"runtime"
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
	testcheck.ErrorIs(t, framehost.DeliverEvent(ctx, f.host, route, wrong, "different type", func(context.Context, string) error {
		t.Fatal("unregistered payload reached native receiver")
		return nil
	}), frame.ErrContractMismatch, "mismatched local event type")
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
	testcheck.ErrorIs(t, f.host.ValidateEventRoute(ctx, route), frame.ErrClosed, "route validation outlived its original use admission")
	work.Finish()
	_, err = use.Close(ctx)
	testcheck.NoError(t, err)
	testcheck.ErrorIs(t, f.host.ValidateEventRoute(ctx, route), frame.ErrClosed, "route survived its original use")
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
	_, err := host.Activate(ctx, source("watch", plugin, "main", "initial", point.Ref()))
	testcheck.NoError(t, err)
	initial, watch, err := host.Watch(ctx, point.Ref())
	testcheck.NoError(t, err)
	revision, err := initial.Revision(point.Ref())
	if err != nil || watch.Err() != nil {
		t.Fatalf("opening watch: revision=%d, err=%v, watch=%v", revision, err, watch.Err())
	}
	for _, name := range []string{"one", "two"} {
		_, err := host.Publish(ctx, name, preparePublication(t, host, setup.InstanceID(), framehost.Offer(name, point).Value(name, name)))
		testcheck.NoError(t, err)
	}
	testcheck.ErrorIs(t, watch.Err(), framehost.ErrResyncRequired, "overflow reason unavailable before draining")
	watch.Close()
	if change, open := <-watch.Changes(); !open || change.Contract != point.Ref() || change.Revision != revision+1 {
		t.Fatalf("buffered revision lost on overflow: %+v, open=%v", change, open)
	}
	if _, open := <-watch.Changes(); open {
		t.Fatal("overflow did not close the stream")
	}
	testcheck.ErrorIs(t, watch.Err(), framehost.ErrResyncRequired, "revision gap silently dropped")
}

type eventDeliveryFixture[T any] struct {
	host             framehost.Host
	hostLifetime     frame.Lifetime
	instanceLifetime frame.Lifetime
	event            framehost.Event[T]
	source, receiver framehost.ExportRef
	binding          framehost.BindingPlan
	owner            frame.Lifetime
	scope            framehost.ScopeGrant
}

func newEventDeliveryFixture[T any](t *testing.T, limits framehost.Limits) eventDeliveryFixture[T] {
	t.Helper()
	ctx := testContext(t)
	hostLifetime := frame.NewLifetime(context.Background())
	host := testHost(t, framehost.Config{Lifetime: hostLifetime, Limits: limits})
	event, err := framehost.NewEvent[T]("delivery.original", "1")
	testcheck.NoError(t, err)
	testcheck.NoError(t, host.Register(event))
	var instanceLifetime frame.Lifetime
	plugin := installNative(t, host, "event", framehost.Unit{
		Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo, Exports: []framehost.ExportDeclaration{{Name: "source", Contract: event.Ref()}, {Name: "receiver", Contract: event.Ref()}}},
		Setup: func(_ context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
			instanceLifetime = setup.Lifetime()
			return []framehost.ExportValue{{Name: "source", Contract: event.Ref()}, {Name: "receiver", Contract: event.Ref()}}, nil
		},
	})
	sender := source("event", plugin, "main", "source", event.Ref())
	receiver := source("event", plugin, "main", "receiver", event.Ref())
	binding, err := host.Activate(ctx, sender, receiver)
	testcheck.NoError(t, err)
	owner, scope := ownerAndScope(t, host)
	return eventDeliveryFixture[T]{host: host, hostLifetime: hostLifetime, instanceLifetime: instanceLifetime, event: event, source: sender, receiver: receiver, binding: binding, owner: owner, scope: scope}
}

func (f eventDeliveryFixture[T]) acquire(t *testing.T) framehost.Use {
	t.Helper()
	use, err := f.host.Acquire(testContext(t), f.binding, framehost.UseConfig{Owner: f.owner, Scope: f.scope})
	testcheck.NoError(t, err)
	t.Cleanup(func() {
		if outcome, err := use.Close(testContext(t)); !outcome.Released || err != nil {
			t.Errorf("original Use close: %+v, %v", outcome, err)
		}
	})
	return use
}

func (f eventDeliveryFixture[T]) route(t *testing.T, sender, receiver framehost.Use) framehost.EventRoute {
	t.Helper()
	route, err := f.host.NewEventRoute(testContext(t), sender, receiver, f.source, f.receiver)
	testcheck.NoError(t, err)
	return route
}

func occupyUseWork(t *testing.T, use framehost.Use) []frame.Work {
	t.Helper()
	ctx := testContext(t)
	var held []frame.Work
	t.Cleanup(func() {
		for _, work := range held {
			work.Finish()
		}
	})
	for {
		work, err := use.Enter(ctx)
		if errors.Is(err, frame.ErrCapacity) {
			break
		}
		testcheck.NoError(t, err)
		held = append(held, work)
	}
	return held
}

func TestEventRouteResolvesOnlyForItsOriginalParticipants(t *testing.T) {
	ctx := testContext(t)
	f := newEventDeliveryFixture[string](t, framehost.Limits{})
	sender, receiver := f.acquire(t), f.acquire(t)
	original := f.route(t, sender, receiver)
	if found, err := f.host.EventRoute(ctx, original.ID(), sender, receiver); err != nil || found != original {
		t.Fatalf("original route: %+v, %v", found, err)
	}
	for _, pair := range [][2]framehost.Use{{receiver, sender}, {sender, sender}, {receiver, receiver}, {{}, receiver}} {
		_, err := f.host.EventRoute(ctx, original.ID(), pair[0], pair[1])
		testcheck.ErrorIs(t, err, framehost.ErrStaleBinding, "substituted participants acquired route")
	}
}

func TestEventDeliveryReservesOneIntervalPerDistinctUse(t *testing.T) {
	ctx := testContext(t)
	fixture := newEventDeliveryFixture[string](t, framehost.Limits{})
	use := fixture.acquire(t)
	copied := use
	route := fixture.route(t, use, copied)
	held := occupyUseWork(t, use)
	if len(held) == 0 {
		t.Fatal("Use admitted no original work intervals")
	}
	held[len(held)-1].Finish()
	var calls int
	deliver := func() error {
		return framehost.DeliverEvent(ctx, fixture.host, route, fixture.event, "original", func(_ context.Context, payload string) error {
			if payload != "original" {
				t.Fatal("delivery changed the original payload")
			}
			calls++
			return nil
		})
	}
	if err := deliver(); err != nil {
		t.Fatalf("one participant needed more than its remaining interval: %v", err)
	}
	if err := deliver(); err != nil || calls != 2 {
		t.Fatalf("delivery retained capacity or repeated its callback: calls=%d error=%v", calls, err)
	}
	remaining, err := use.Enter(ctx)
	if err != nil {
		t.Fatalf("delivery leaked its original interval: %v", err)
	}
	defer remaining.Finish()
	if extra, err := use.Enter(ctx); !errors.Is(err, frame.ErrCapacity) {
		if extra.Valid() {
			extra.Finish()
		}
		t.Fatalf("delivery released another caller's interval: %v", err)
	}
}

func TestEventRouteReservesOneResourcePerDistinctUse(t *testing.T) {
	ctx := testContext(t)
	fixture := newEventDeliveryFixture[string](t, framehost.Limits{})
	use := fixture.acquire(t)
	lifetime := use.Lifetime()
	var held []frame.ResourceHandle
	t.Cleanup(func() {
		for _, resource := range held {
			testcheck.Check(t, resource.ConfirmReleased(nil))
		}
	})
	for {
		resource, err := lifetime.Own(frame.Resource{Name: "original caller", Close: func(context.Context) (frame.ReleaseState, error) { return frame.ResourceReleased, nil }})
		if errors.Is(err, frame.ErrCapacity) {
			break
		}
		testcheck.NoError(t, err)
		held = append(held, resource)
	}
	if len(held) == 0 {
		t.Fatal("Use admitted no original resources")
	}
	testcheck.NoError(t, held[len(held)-1].ConfirmReleased(nil))
	copied := use
	route, err := fixture.host.NewEventRoute(ctx, use, copied, fixture.source, fixture.receiver)
	if err != nil {
		t.Fatalf("one participant needed more than its remaining resource: %v", err)
	}
	_, err = fixture.host.NewEventRoute(ctx, use, copied, fixture.source, fixture.receiver)
	testcheck.ErrorIs(t, err, frame.ErrCapacity, "route released another caller's resource")
	if err := fixture.host.ValidateEventRoute(ctx, route); err != nil {
		t.Fatalf("refused route replaced its original predecessor: %v", err)
	}
}

func TestEventDeliveryReadsOriginalPermission(t *testing.T) {
	previous := runtime.GOMAXPROCS(1)
	defer runtime.GOMAXPROCS(previous)
	for _, authority := range []string{"host", "owner", "scope", "instance"} {
		t.Run(authority, func(t *testing.T) {
			ctx := testContext(t)
			fixture := newEventDeliveryFixture[string](t, framehost.Limits{})
			use := fixture.acquire(t)
			route := fixture.route(t, use, use)
			cause := errors.New("original authority cancelled")
			err := framehost.DeliverEvent(ctx, fixture.host, route, fixture.event, "payload", func(context.Context, string) error {
				switch authority {
				case "host":
					fixture.hostLifetime.Cancel(cause)
				case "owner":
					fixture.owner.Cancel(cause)
				case "scope":
					fixture.host.Admission().FenceScope(fixture.scope.ID())
				case "instance":
					fixture.instanceLifetime.Cancel(cause)
				}
				return nil
			})
			denied := errors.Is(err, frame.ErrClosed)
			if authority == "scope" {
				denied = denied || errors.Is(err, framehost.ErrFenced)
			} else {
				denied = denied || errors.Is(err, context.Canceled) && errors.Is(err, cause)
			}
			if !denied {
				t.Fatalf("pending notification overrode original permission: %v", err)
			}
		})
	}
}

func TestEventDeliveryRefusalReleasesOnlyItsOwnIntervals(t *testing.T) {
	ctx := testContext(t)
	fixture := newEventDeliveryFixture[string](t, framehost.Limits{})
	sender, receiver := fixture.acquire(t), fixture.acquire(t)
	route := fixture.route(t, sender, receiver)
	sourceWork, receiverWork := occupyUseWork(t, sender), occupyUseWork(t, receiver)
	if len(sourceWork) == 0 || len(receiverWork) == 0 {
		t.Fatal("Use admitted no original work intervals")
	}
	sourceWork[len(sourceWork)-1].Finish()
	var calls int
	deliver := func() error {
		return framehost.DeliverEvent(ctx, fixture.host, route, fixture.event, "payload", func(context.Context, string) error {
			calls++
			return nil
		})
	}
	if err := deliver(); !errors.Is(err, frame.ErrCapacity) || calls != 0 {
		t.Fatalf("refused receiver reached application code: calls=%d error=%v", calls, err)
	}
	remaining, err := sender.Enter(ctx)
	if err != nil {
		t.Fatalf("refused delivery retained its sender interval: %v", err)
	}
	remaining.Finish()
	if extra, err := receiver.Enter(ctx); !errors.Is(err, frame.ErrCapacity) {
		if extra.Valid() {
			extra.Finish()
		}
		t.Fatalf("refused delivery released another receiver interval: %v", err)
	}
	receiverWork[len(receiverWork)-1].Finish()
	if err := deliver(); err != nil || calls != 1 {
		t.Fatalf("original route could not deliver after capacity returned: calls=%d error=%v", calls, err)
	}
}

func TestEventDeliveryReadsOriginalParticipantCancellation(t *testing.T) {
	previous := runtime.GOMAXPROCS(1)
	defer runtime.GOMAXPROCS(previous)
	for _, scenario := range []struct {
		name       string
		sourceEnds bool
		failure    bool
	}{
		{name: "source", sourceEnds: true},
		{name: "receiver"},
		{name: "source with callback failure", sourceEnds: true, failure: true},
		{name: "receiver with callback failure", failure: true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			ctx := testContext(t)
			fixture := newEventDeliveryFixture[string](t, framehost.Limits{})
			sender, receiver := fixture.acquire(t), fixture.acquire(t)
			route := fixture.route(t, sender, receiver)
			cause := errors.New("original participant stopped")
			var callbackFailure error
			if scenario.failure {
				callbackFailure = errors.New("original callback failure")
			}
			var calls int
			err := framehost.DeliverEvent(ctx, fixture.host, route, fixture.event, "payload", func(context.Context, string) error {
				calls++
				participant := receiver
				if scenario.sourceEnds {
					participant = sender
				}
				participant.Lifetime().BeginClose(cause)
				return callbackFailure
			})
			if calls != 1 || !errors.Is(err, context.Canceled) || !errors.Is(err, cause) || callbackFailure != nil && !errors.Is(err, callbackFailure) {
				t.Fatalf("queued notification replaced the original delivery conclusion: calls=%d error=%v", calls, err)
			}
		})
	}
}

func TestInterruptedEventDeliveryReleasesItsOriginalIntervals(t *testing.T) {
	cause := errors.New("original event callback interrupted")
	ctx := testContext(t)
	fixture := newEventDeliveryFixture[string](t, framehost.Limits{})
	sender, receiver := fixture.acquire(t), fixture.acquire(t)
	route := fixture.route(t, sender, receiver)
	completed := make(chan any, 1)
	go func() {
		defer func() { completed <- recover() }()
		_ = framehost.DeliverEvent(ctx, fixture.host, route, fixture.event, "payload", func(context.Context, string) error {
			panic(cause)
		})
		t.Error("interrupted callback returned normally")
	}()
	select {
	case recovered := <-completed:
		if recovered != cause {
			t.Fatalf("original callback interruption changed: %v", recovered)
		}
	case <-ctx.Done():
		t.Fatal("original callback did not finish")
	}
	for _, use := range []framehost.Use{sender, receiver} {
		if outcome, err := use.Close(ctx); !outcome.Released || err != nil {
			t.Fatalf("interrupted delivery retained its original Use: %+v, %v", outcome, err)
		}
	}
}

func TestEventRouteHandleCopiesRetainOnlyTheirOriginalAuthority(t *testing.T) {
	ctx := testContext(t)
	f := newEventDeliveryFixture[string](t, framehost.Limits{MaxEventRoutes: 1})
	use := f.acquire(t)
	route := f.route(t, use, use)
	original := route
	route = framehost.EventRoute{}
	testcheck.ErrorIs(t, f.host.ValidateEventRoute(ctx, route), frame.ErrInvalid, "zero handle retained authority")
	if original.ID() == "" || original.Source() != f.source || original.Receiver() != f.receiver {
		t.Fatal("copy lost its original identity")
	}
	if err := f.host.ValidateEventRoute(ctx, original); err != nil {
		t.Fatalf("copy lost its original authority: %v", err)
	}
	var delivered string
	if err := framehost.DeliverEvent(ctx, f.host, original, f.event, "payload", func(_ context.Context, value string) error {
		delivered = value
		return nil
	}); err != nil || delivered != "payload" {
		t.Fatalf("copy could not deliver: %q, %v", delivered, err)
	}
	_, err := f.host.NewEventRoute(ctx, use, use, f.source, f.receiver)
	testcheck.ErrorIs(t, err, frame.ErrCapacity, "copy created a second capacity owner")
	if result, err := use.Close(ctx); err != nil || !result.Released {
		t.Fatalf("original Use did not release: %+v, %v", result, err)
	}
	testcheck.ErrorIs(t, f.host.ValidateEventRoute(ctx, original), frame.ErrClosed, "copy outlived its original Use")
	next := f.acquire(t)
	if _, err := f.host.NewEventRoute(ctx, next, next, f.source, f.receiver); err != nil {
		t.Fatalf("overwritten handle retained Host capacity: %v", err)
	}
	if result, err := next.Close(ctx); err != nil || !result.Released {
		t.Fatalf("next Use did not release: %+v, %v", result, err)
	}
}
