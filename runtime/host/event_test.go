package host_test

import (
	"context"
	"encoding/json/jsontext"
	"errors"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"weak"

	"github.com/Tangerg/frame/internal/testcheck"
	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/sdk/go"
	"github.com/Tangerg/frame/sdk/go/value"
)

func TestNativeEventRouteIsOwnedByUsesAndCallbackCanReenter(t *testing.T) {
	ctx := testContext(t)
	f := newEventDeliveryFixture[*int](t, framehost.Limits{})
	use := f.acquire(t)
	route := f.route(t, use, use)
	ref := f.event.Ref()
	wrong, err := frame.NewEvent[string](ref.Name, ref.Version)
	testcheck.NoError(t, err)
	testcheck.ErrorIs(t, framehost.DeliverEvent(ctx, f.host, route, wrong, "different type", func(context.Context, string) error {
		t.Fatal("unregistered payload reached native receiver")
		return nil
	}), frame.ErrContractMismatch, "mismatched local event type")
	value := 7
	testcheck.NoError(t, framehost.DeliverEvent(ctx, f.host, route, f.event, &value, func(callbackCtx context.Context, payload *int) error {
		testcheck.Equal(t, payload, &value, "native payload was serialized")
		_, err := f.host.Snapshot(callbackCtx, "", ref)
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

func TestWatchBeginsWithTheViewOfItsRealm(t *testing.T) {
	ctx := testContext(t)
	contract, err := frame.NewContract[string]("watch.realm", "1")
	testcheck.NoError(t, err)
	driver := realmValueDriver{contract: contract, bound: true}
	host := testHost(t, framehost.Config{Drivers: []framehost.Driver{driver}})
	testcheck.NoError(t, host.Register(contract))
	plugin := installNative(t, host, "provider", frame.Unit{Declaration: frame.UnitDeclaration{ID: "main", Profile: driver.Profile(), Exports: []frame.ExportDeclaration{{Name: "value", Contract: contract.Ref()}}}})
	_, err = activate(ctx, host, framehost.PlanRequest{Realm: "own", Roots: []frame.ExportRef{source("provider", plugin, "main", "value", contract.Ref())}})
	testcheck.NoError(t, err)
	for realm, visible := range map[framehost.RealmID]int{"own": 1, "other": 0, "": 0} {
		initial, watch, err := host.Watch(ctx, realm, contract.Ref())
		testcheck.NoError(t, err)
		watch.Close()
		members, err := initial.Candidates(contract.Ref())
		if err != nil || len(members) != visible {
			t.Errorf("Realm %q sees %d members instead of %d: %v", realm, len(members), visible, err)
		}
	}
}

func TestWatchOverflowRequiresResnapshot(t *testing.T) {
	ctx := testContext(t)
	host := testHost(t, framehost.Config{Limits: framehost.Limits{WatchBuffer: 1, MaxWatches: 2}})
	point, _ := frame.NewPoint[string, string]("example.watch", "1")
	other, _ := frame.NewPoint[string, string]("example.other-watch", "1")
	testcheck.NoError(t, host.Register(point, other))
	var setup frame.Setup
	plugin := installNative(t, host, "watch", frame.Unit{
		Declaration: frame.UnitDeclaration{ID: "main", Profile: frame.NativeGo, Exports: []frame.ExportDeclaration{
			{Name: "initial", Contract: point.Ref()}, {Name: "other", Contract: other.Ref()},
		}},
		Setup: func(_ context.Context, s frame.Setup) ([]frame.ExportValue, error) {
			setup = s
			return []frame.ExportValue{
				frame.Offer("initial", point).Value("initial", "initial"),
				frame.Offer("other", other).Value("other", "other"),
			}, nil
		},
	})
	_, err := activate(ctx, host, exportRoots(source("watch", plugin, "main", "initial", point.Ref())))
	testcheck.NoError(t, err)
	initial, watch, err := host.Watch(ctx, "", point.Ref(), other.Ref())
	testcheck.NoError(t, err)
	_, unrelated, err := host.Watch(ctx, "", other.Ref())
	testcheck.NoError(t, err)
	revision, err := initial.Revision(point.Ref())
	if err != nil || watch.Err() != nil {
		t.Fatalf("opening watch: revision=%d, err=%v, watch=%v", revision, err, watch.Err())
	}
	for _, name := range []string{"one", "two"} {
		_, err := host.Publish(ctx, preparePublication(t, host, setup.InstanceID(), frame.Offer(name, point).Value(name, name)))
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
	_, replacement, err := host.Watch(ctx, "", other.Ref())
	testcheck.NoError(t, err)
	result, err := host.Publish(ctx, preparePublication(t, host, setup.InstanceID(), frame.Offer("changed", other).Value("changed", "changed")))
	testcheck.NoError(t, err)
	for _, subscriber := range []framehost.Watch{unrelated, replacement} {
		change := testcheck.Await(t, ctx, subscriber.Changes(), "other contract change")
		testcheck.Equal(t, change, framehost.Change{Contract: other.Ref(), Revision: result.Revision}, "wrong watch delivery")
	}
}

type eventDeliveryFixture[T any] struct {
	host             framehost.Host
	hostLifetime     frame.Lifetime
	instanceLifetime frame.Lifetime
	event            frame.Event[T]
	source, receiver frame.ExportRef
	binding          framehost.BindingPlan
	owner            frame.Lifetime
	scope            framehost.ScopeGrant
}

func newEventDeliveryFixture[T any](t *testing.T, limits framehost.Limits) eventDeliveryFixture[T] {
	t.Helper()
	ctx := testContext(t)
	hostLifetime := frame.NewLifetime(context.Background())
	host := testHost(t, framehost.Config{Lifetime: hostLifetime, Limits: limits})
	event, err := frame.NewEvent[T]("delivery.original", "1")
	testcheck.NoError(t, err)
	testcheck.NoError(t, host.Register(event))
	var instanceLifetime frame.Lifetime
	plugin := installNative(t, host, "event", frame.Unit{
		Declaration: frame.UnitDeclaration{ID: "main", Profile: frame.NativeGo, Exports: []frame.ExportDeclaration{{Name: "source", Contract: event.Ref()}, {Name: "receiver", Contract: event.Ref()}}},
		Setup: func(_ context.Context, setup frame.Setup) ([]frame.ExportValue, error) {
			instanceLifetime = setup.Lifetime()
			return []frame.ExportValue{{Name: "source", Contract: event.Ref()}, {Name: "receiver", Contract: event.Ref()}}, nil
		},
	})
	sender := source("event", plugin, "main", "source", event.Ref())
	receiver := source("event", plugin, "main", "receiver", event.Ref())
	binding, err := activate(ctx, host, exportRoots(sender, receiver))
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

func TestEventDeliveryReservesOneIntervalPerDistinctUse(t *testing.T) {
	ctx := testContext(t)
	fixture := newEventDeliveryFixture[string](t, framehost.Limits{})
	use := fixture.acquire(t)
	route := fixture.route(t, use, use)
	held := occupyUseWork(t, use)
	if len(held) == 0 {
		t.Fatal("Use admitted no original work intervals")
	}
	held[len(held)-1].Finish()
	var calls int
	deliver := func() error {
		return framehost.DeliverEvent(ctx, fixture.host, route, fixture.event, "original", func(_ context.Context, payload string) error {
			testcheck.Equal(t, payload, "original", "delivery changed the original payload")
			calls++
			return nil
		})
	}
	testcheck.ErrorIs(t, deliver(), nil, "one participant needed more than its remaining interval")
	if err := deliver(); err != nil || calls != 2 {
		t.Fatalf("delivery retained capacity or repeated its callback: calls=%d error=%v", calls, err)
	}
	remaining, err := use.Enter(ctx)
	testcheck.ErrorIs(t, err, nil, "delivery leaked its original interval")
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
	route, err := fixture.host.NewEventRoute(ctx, use, use, fixture.source, fixture.receiver)
	testcheck.ErrorIs(t, err, nil, "one participant needed more than its remaining resource")
	_, err = fixture.host.NewEventRoute(ctx, use, use, fixture.source, fixture.receiver)
	testcheck.ErrorIs(t, err, frame.ErrCapacity, "route released another caller's resource")
	testcheck.ErrorIs(t, fixture.host.ValidateEventRoute(ctx, route), nil, "refused route replaced its original predecessor")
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
	testcheck.ErrorIs(t, err, nil, "refused delivery retained its sender interval")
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
	recovered := testcheck.Await(t, ctx, completed, "original callback did not finish")
	if recovered != cause {
		t.Fatalf("original callback interruption changed: %v", recovered)
	}
	for _, use := range []framehost.Use{sender, receiver} {
		if outcome, err := use.Close(ctx); !outcome.Released || err != nil {
			t.Fatalf("interrupted delivery retained its original Use: %+v, %v", outcome, err)
		}
	}
}

func TestEventRouteEndsWithItsUse(t *testing.T) {
	ctx := testContext(t)
	f := newEventDeliveryFixture[string](t, framehost.Limits{MaxEventRoutes: 1})
	use := f.acquire(t)
	route := f.route(t, use, use)
	testcheck.ErrorIs(t, f.host.ValidateEventRoute(ctx, framehost.EventRoute{}), frame.ErrInvalid, "zero handle retained authority")
	if route.Source() != f.source || route.Receiver() != f.receiver {
		t.Fatal("route lost its original identity")
	}
	testcheck.ErrorIs(t, f.host.ValidateEventRoute(ctx, route), nil, "route lost its original authority")
	var delivered string
	if err := framehost.DeliverEvent(ctx, f.host, route, f.event, "payload", func(_ context.Context, value string) error {
		delivered = value
		return nil
	}); err != nil || delivered != "payload" {
		t.Fatalf("route could not deliver: %q, %v", delivered, err)
	}
	_, err := f.host.NewEventRoute(ctx, use, use, f.source, f.receiver)
	testcheck.ErrorIs(t, err, frame.ErrCapacity, "one Use pair gained a second route")
	if result, err := use.Close(ctx); err != nil || !result.Released {
		t.Fatalf("original Use did not release: %+v, %v", result, err)
	}
	testcheck.ErrorIs(t, f.host.ValidateEventRoute(ctx, route), frame.ErrClosed, "route outlived its original Use")
	next := f.acquire(t)
	_, err = f.host.NewEventRoute(ctx, next, next, f.source, f.receiver)
	testcheck.ErrorIs(t, err, nil, "closed route retained Host capacity")
	if result, err := next.Close(ctx); err != nil || !result.Released {
		t.Fatalf("next Use did not release: %+v, %v", result, err)
	}
}

func TestPublicationPreparationCancelsItsAdmissionWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		host := testHost(t, framehost.Config{})
		point := metadataTestPoint[string](t, host)
		var instance string
		plugin := installNative(t, host, "provider", frame.Unit{
			Declaration: frame.UnitDeclaration{ID: "main", Profile: frame.NativeGo, Exports: []frame.ExportDeclaration{{Name: "member", Contract: point.Ref()}}},
			Setup: func(_ context.Context, setup frame.Setup) ([]frame.ExportValue, error) {
				instance = setup.InstanceID()
				return []frame.ExportValue{frame.Offer("member", point).Value("original", "value")}, nil
			},
		})
		_, err := activate(t.Context(), host, exportRoots(source("provider", plugin, "main", "member", point.Ref())))
		testcheck.NoError(t, err)
		entered, resume, left := make(chan struct{}), make(chan struct{}), make(chan error, 1)
		go func() {
			left <- host.Admission().Admit(t.Context(), func(context.Context) error {
				close(entered)
				<-resume
				return nil
			})
		}()
		<-entered
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		prepared := make(chan error, 1)
		go func() {
			_, err := host.PreparePublication(ctx, instance, frame.Offer("dynamic", point).Value("next", "value"))
			prepared <- err
		}()
		synctest.Wait()
		cancel()
		synctest.Wait()
		select {
		case err := <-prepared:
			testcheck.ErrorIs(t, err, context.Canceled, "publication preparation lost caller cancellation")
		default:
			t.Error("publication preparation waited on instance lifetime after caller cancellation")
		}
		close(resume)
		testcheck.NoError(t, <-left)
	})
}

func TestDynamicPublicationCannotReplaceDeclaredSetup(t *testing.T) {
	for _, scenario := range []struct {
		name  string
		depth int
	}{{"direct", 1}, {"transitive", 2}} {
		t.Run(scenario.name, func(t *testing.T) {
			depth := scenario.depth
			ctx := testContext(t)
			var retained value.JSON
			business := framehost.UseOwner{ID: "consumer.documents", Held: func(_ context.Context, id frame.InstallationID) ([]value.Digest, error) {
				if retained == (value.JSON{}) {
					return nil, nil
				}
				binding, err := framehost.ParseBinding(retained.Bytes())
				if err != nil {
					return nil, err
				}
				var releases []value.Digest
				for _, dependency := range binding.Dependencies() {
					if dependency.InstallationID == id {
						releases = append(releases, dependency.Release)
					}
				}
				return releases, nil
			}}
			host := testHost(t, framehost.Config{UseOwners: []framehost.UseOwner{business}})
			point, _ := frame.NewPoint[string, string]("example.binding.inputs", "1")
			service, _ := frame.NewContract[string]("example.binding.output", "1")
			testcheck.NoError(t, host.Register(point, service))
			var providerID string
			provider := installNative(t, host, "provider", frame.Unit{
				Declaration: frame.UnitDeclaration{ID: "main", Profile: frame.NativeGo, Exports: []frame.ExportDeclaration{{Name: "input", Contract: point.Ref()}}},
				Setup: func(_ context.Context, setup frame.Setup) ([]frame.ExportValue, error) {
					providerID = setup.InstanceID()
					return []frame.ExportValue{frame.Offer("input", point).Value("original", "original-value")}, nil
				},
			})
			providerSource := source("provider", provider, "main", "input", point.Ref())
			_, err := activate(ctx, host, exportRoots(providerSource))
			testcheck.NoError(t, err)
			var setups atomic.Int64
			plugins := []*frame.Plugin{provider}
			root := providerSource
			for _, id := range []string{"consumer", "downstream"}[:depth] {
				dependency := root
				consumer := installNative(t, host, id, frame.Unit{
					Declaration: frame.UnitDeclaration{
						ID: "main", Profile: frame.NativeGo,
						Imports: []frame.ImportDeclaration{{Slot: "input", Contract: dependency.Contract, Fixed: []frame.ExportRef{dependency}}}, Exports: []frame.ExportDeclaration{{Name: "output", Contract: service.Ref()}},
					},
					Setup: func(_ context.Context, setup frame.Setup) ([]frame.ExportValue, error) {
						setups.Add(1)
						inputs, err := setup.Imports("input")
						if err != nil {
							return nil, err
						}
						return []frame.ExportValue{frame.Export("output", service).Value(inputs[0].Value.(string))}, nil
					},
				})
				plugins = append(plugins, consumer)
				root = source(id, consumer, "main", "output", service.Ref())
			}
			plan, err := host.Plan(ctx, exportRoots(root))
			testcheck.NoError(t, err)
			owner, grant := ownerAndScope(t, host)
			testcheck.NoError(t, host.Admission().Admit(ctx, func(admitted context.Context) error {
				if err := host.Admission().ValidateScope(grant); err != nil {
					return err
				}
				binding, err := host.ValidatePlanUnder(admitted, plan)
				if err != nil {
					return err
				}
				retained, err = binding.Canonical()
				return err
			}))
			snapshot, err := host.Snapshot(ctx, "", point.Ref())
			testcheck.NoError(t, err)
			candidates, err := framehost.Candidates(snapshot, point)
			if err != nil || len(candidates) != 1 {
				t.Fatalf("original candidate: %v, %v", candidates, err)
			}
			testcheck.NoError(t, host.Withdraw(ctx, candidates[0].ID()))
			_, err = host.Publish(ctx, preparePublication(t, host, providerID, frame.Offer("input", point).Value("dynamic", "dynamic-value")))
			testcheck.NoError(t, err)
			err = host.Admission().Admit(ctx, func(admitted context.Context) error {
				_, err := host.ValidatePlanUnder(admitted, plan)
				return err
			})
			testcheck.ErrorIs(t, err, framehost.ErrUnavailable, "dynamic replacement entered durable admission")
			use, err := host.Acquire(ctx, plan, framehost.UseConfig{Owner: owner, Scope: grant})
			if !errors.Is(err, framehost.ErrUnavailable) || use.Valid() || setups.Load() != 0 {
				t.Fatalf("dynamic replacement reached setup: use=%v, err=%v, setups=%d", use, err, setups.Load())
			}
			var records []framehost.InstallationRecord
			for _, id := range []frame.InstallationID{"provider", "consumer", "downstream"}[:depth+1] {
				record, _ := host.Installation(id)
				records = append(records, record)
			}
			_, err = owner.Close(ctx)
			testcheck.NoError(t, err)
			_, err = host.Close(ctx)
			testcheck.NoError(t, err)
			admission := framehost.NewAdmission()
			restored := testHost(t, framehost.Config{
				Authority: durableDouble{InstallationStore: newRestorationStore(records...), ExecutionProtection: acceptedProtection{}, admission: admission},
				UseOwners: []framehost.UseOwner{business},
				ReadAcceptedBinding: func(admitted context.Context, id string, scope framehost.ScopeGrant) (framehost.BindingSnapshot, error) {
					if err := admission.CheckAdmitted(admitted); err != nil {
						return framehost.BindingSnapshot{}, err
					}
					if id != "original-record" || scope.ID() != grant.ID() {
						return framehost.BindingSnapshot{}, framehost.ErrUnavailable
					}
					return framehost.ParseBinding(retained.Bytes())
				},
			})
			testcheck.NoError(t, restored.Register(point, service))
			testcheck.NoError(t, restored.Restore(ctx, plugins))
			newOwner, newScope := ownerAndScope(t, restored)
			recovered, err := restored.AcquireRecord(ctx, "", "original-record", framehost.UseConfig{Owner: newOwner, Scope: newScope})
			testcheck.NoError(t, err)
			testcheck.NoError(t, framehost.BorrowExport(ctx, recovered, root, func(_ context.Context, value string) error {
				testcheck.Equal(t, value, "original-value", "reconstructed setup used")
				return nil
			}))
			binding, err := framehost.ParseBinding(retained.Bytes())
			testcheck.NoError(t, err)
			originalID, _ := binding.Identity()
			restoredID, _ := recovered.Binding().Identity()
			if originalID != restoredID || setups.Load() != int64(depth) {
				t.Fatalf("reconstruction changed the original graph: identity=%v, setups=%d", originalID == restoredID, setups.Load())
			}
		})
	}
}

func TestSetupRechecksOriginalExportAfterSlowPreparation(t *testing.T) {
	ctx := testContext(t)
	host := testHost(t, framehost.Config{})
	point, _ := frame.NewPoint[string, string]("example.slow.inputs", "1")
	service, _ := frame.NewContract[string]("example.slow.output", "1")
	testcheck.NoError(t, host.Register(point, service))
	var providerID string
	provider := installNative(t, host, "provider", frame.Unit{
		Declaration: frame.UnitDeclaration{ID: "main", Profile: frame.NativeGo, Exports: []frame.ExportDeclaration{{Name: "input", Contract: point.Ref()}}},
		Setup: func(_ context.Context, setup frame.Setup) ([]frame.ExportValue, error) {
			providerID = setup.InstanceID()
			return []frame.ExportValue{frame.Offer("input", point).Value("original", "original-value")}, nil
		},
	})
	dependency := source("provider", provider, "main", "input", point.Ref())
	entered, resume := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(resume) })
	defer unblock()
	consumer := installNative(t, host, "consumer", frame.Unit{
		Declaration: frame.UnitDeclaration{
			ID: "main", Profile: frame.NativeGo,
			Imports: []frame.ImportDeclaration{{Slot: "input", Contract: point.Ref(), Fixed: []frame.ExportRef{dependency}}}, Exports: []frame.ExportDeclaration{{Name: "output", Contract: service.Ref()}},
		},
		Setup: func(ctx context.Context, setup frame.Setup) ([]frame.ExportValue, error) {
			inputs, err := setup.Imports("input")
			if err != nil {
				return nil, err
			}
			close(entered)
			select {
			case <-resume:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			return []frame.ExportValue{frame.Export("output", service).Value(inputs[0].Value.(string))}, nil
		},
	})
	root := source("consumer", consumer, "main", "output", service.Ref())
	finished := make(chan error, 1)
	go func() { _, err := activate(ctx, host, exportRoots(root)); finished <- err }()
	testcheck.Await(t, ctx, entered, "entered")
	snapshot, err := host.Snapshot(ctx, "", point.Ref())
	testcheck.NoError(t, err)
	candidates, err := framehost.Candidates(snapshot, point)
	if err != nil || len(candidates) != 1 {
		t.Fatalf("original candidate: %v, %v", candidates, err)
	}
	testcheck.NoError(t, host.Withdraw(ctx, candidates[0].ID()))
	_, err = host.Publish(ctx, preparePublication(t, host, providerID, frame.Offer("input", point).Value("dynamic", "dynamic-value")))
	testcheck.NoError(t, err)
	unblock()
	testcheck.ErrorIs(t, <-finished, framehost.ErrUnavailable, "slow setup outlived its original export admission")
}

func TestSetupDeclarationOwnsExportReconstruction(t *testing.T) {
	host := testHost(t, framehost.Config{})
	service, err := frame.NewContract[string]("example.reconstruction.service", "1")
	testcheck.NoError(t, err)
	point, err := frame.NewPoint[string, string]("example.reconstruction.point", "1")
	testcheck.NoError(t, err)
	testcheck.NoError(t, host.Register(service, point))
	plugin := installNative(t, host, "provider", frame.Unit{
		Declaration: frame.UnitDeclaration{ID: "main", Profile: frame.NativeGo, Exports: []frame.ExportDeclaration{{Name: "service", Contract: service.Ref()}, {Name: "declared", Contract: point.Ref()}}},
		Setup: func(context.Context, frame.Setup) ([]frame.ExportValue, error) {
			return []frame.ExportValue{
				{Name: "service", Contract: service.Ref(), Value: "service value"},
				{Name: "declared", Contract: point.Ref(), Metadata: "declared metadata", Value: "declared value"},
				{Name: "dynamic", Contract: point.Ref(), Metadata: "dynamic metadata", Value: "dynamic value"},
			}, nil
		},
	})
	_, err = activate(t.Context(), host, unitRoot(frame.UnitRef{InstallationID: "provider", Release: plugin.Revision(), UnitID: "main"}))
	testcheck.NoError(t, err)
	owner, scope := ownerAndScope(t, host)
	config := framehost.UseConfig{Owner: owner, Scope: scope}
	for _, test := range []struct {
		name     string
		contract frame.ContractRef
		declared bool
	}{
		{name: "service", contract: service.Ref(), declared: true},
		{name: "declared", contract: point.Ref(), declared: true},
		{name: "dynamic", contract: point.Ref()},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := source("provider", plugin, "main", test.name, test.contract)
			if test.declared {
				plan, err := host.Plan(t.Context(), exportRoots(root))
				testcheck.NoError(t, err)
				_, err = plan.Snapshot()
				testcheck.ErrorIs(t, err, nil, "declared plan cannot reconstruct its slot")
				use, err := host.Acquire(t.Context(), plan, config)
				testcheck.ErrorIs(t, err, nil, "exact acquisition lost the declared slot")
				_, err = use.Close(t.Context())
				testcheck.NoError(t, err)
			}
			snapshot, err := host.Snapshot(t.Context(), "", test.contract)
			testcheck.NoError(t, err)
			candidates, err := snapshot.Candidates(test.contract)
			testcheck.NoError(t, err)
			var selected []framehost.CandidateRef
			for _, candidate := range candidates {
				if candidate.Source() == root {
					selected = append(selected, candidate)
				}
			}
			testcheck.Equal(t, len(selected), 1, "expected one original publication, got")
			selection, err := framehost.SelectRefs(snapshot, test.contract, "original", selected...)
			testcheck.NoError(t, err)
			captured, err := framehost.Capture(snapshot, selection)
			testcheck.NoError(t, err)
			_, err = captured.Snapshot()
			if test.declared && err != nil || !test.declared && !errors.Is(err, frame.ErrInvalid) {
				t.Fatalf("captured reconstruction disagrees with declaration=%t: %v", test.declared, err)
			}
			use, err := host.Acquire(t.Context(), captured, config)
			testcheck.ErrorIs(t, err, nil, "captured acquisition")
			testcheck.NoError(t, framehost.BorrowExport(t.Context(), use, root, func(_ context.Context, value string) error {
				if value != test.name+" value" {
					t.Errorf("borrowed another publication: %q", value)
				}
				return nil
			}))
			_, err = use.Close(t.Context())
			testcheck.NoError(t, err)
		})
	}
}

type blockedPublicationMetadata struct {
	value.JSON
	entered chan struct{}
	resume  chan struct{}
}

func (m blockedPublicationMetadata) MarshalJSONTo(encoder *jsontext.Encoder) error {
	if m.entered != nil {
		close(m.entered)
		<-m.resume
	}
	return m.JSON.MarshalJSONTo(encoder)
}

func TestPublicationPreparationRetainsItsInstanceUntilCallbackReturns(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		host := testHost(t, framehost.Config{})
		point := metadataTestPoint[blockedPublicationMetadata](t, host)
		encoded, err := value.ParseJSON([]byte(`"metadata"`))
		testcheck.NoError(t, err)
		var instance string
		cleaned := make(chan struct{})
		plugin := installNative(t, host, "publisher", frame.Unit{
			Declaration: frame.UnitDeclaration{ID: "main", Profile: frame.NativeGo, Exports: []frame.ExportDeclaration{{Name: "member", Contract: point.Ref()}}},
			Setup: func(_ context.Context, setup frame.Setup) ([]frame.ExportValue, error) {
				instance = setup.InstanceID()
				if _, err := setup.Cleanup("original provider", func() error { close(cleaned); return nil }); err != nil {
					return nil, err
				}
				return []frame.ExportValue{frame.Offer("member", point).Value(blockedPublicationMetadata{JSON: encoded}, "value")}, nil
			},
		})
		_, err = activate(t.Context(), host, exportRoots(source("publisher", plugin, "main", "member", point.Ref())))
		testcheck.NoError(t, err)
		entered, resume := make(chan struct{}), make(chan struct{})
		finished := make(chan error, 1)
		go func() {
			request, err := host.PreparePublication(t.Context(), instance, frame.Offer("dynamic", point).Value(blockedPublicationMetadata{JSON: encoded, entered: entered, resume: resume}, "value"))
			if request.Valid() {
				t.Error("retired instance produced publication authority")
			}
			finished <- err
		}()
		<-entered
		testcheck.NoError(t, host.Retire(t.Context(), "publisher"))
		synctest.Wait()
		select {
		case <-cleaned:
			t.Error("provider cleaned while its metadata callback was still running")
		default:
		}
		close(resume)
		testcheck.Error(t, <-finished, "publication preparation accepted a retired instance")
		testcheck.NoError(t, host.WaitInstanceRetired(t.Context(), instance))
		select {
		case <-cleaned:
		default:
			t.Fatal("provider did not clean after its original callback returned")
		}
	})
}

func TestWithdrawnPayloadsLiveOnlyThroughTheirAcceptedUse(t *testing.T) {
	ctx := testContext(t)
	host := testHost(t, framehost.Config{})
	point, err := frame.NewPoint[string, *retainedPayload]("test.retention", "1")
	testcheck.NoError(t, err)
	testcheck.NoError(t, host.Register(point))
	refs := make(map[string]weak.Pointer[retainedPayload])
	offer := func(name string) frame.ExportValue {
		payload := new(retainedPayload)
		refs[name] = weak.Make(payload)
		return frame.Offer(name, point).Value(name, payload)
	}
	plugin := installNative(t, host, "publisher", frame.Unit{
		Declaration: frame.UnitDeclaration{ID: "main", Profile: frame.NativeGo, Exports: []frame.ExportDeclaration{{Name: "initial", Contract: point.Ref()}}},
		Setup: func(context.Context, frame.Setup) ([]frame.ExportValue, error) {
			return []frame.ExportValue{offer("initial")}, nil
		},
	})
	owner, scope := ownerAndScope(t, host)
	running, err := start(ctx, host, scope, frame.UnitRef{InstallationID: "publisher", Release: plugin.Revision(), UnitID: "main"})
	testcheck.NoError(t, err)
	t.Cleanup(func() { testcheck.Check(t, running.Stop(testContext(t))) })
	_, err = host.Publish(ctx, preparePublication(t, host, running.ID(), offer("dynamic")))
	testcheck.NoError(t, err)
	snapshot, err := host.Snapshot(ctx, "", point.Ref())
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
		t.Run(name, func(t *testing.T) { testcheck.Collected(t, ref, "a withdrawn payload") })
	}
	runtime.KeepAlive(host)
}

type publicationMetadata func()

func (m publicationMetadata) MarshalJSON() ([]byte, error) {
	m()
	return []byte(`"metadata"`), nil
}

func scopedPublisher(t *testing.T) (framehost.Host, framehost.ScopeGrant, framehost.RunningUnit, frame.Point[string, string]) {
	t.Helper()
	host := testHost(t, framehost.Config{})
	descriptor := []byte(`{"protocol":"publication-test"}`)
	value, err := frame.NewDescriptorContract[string]("publication.value", "1", descriptor)
	testcheck.NoError(t, err)
	point, err := frame.NewPortablePoint[string]("publication.point", "1", []byte(`{"type":"string"}`), value)
	testcheck.NoError(t, err)
	testcheck.NoError(t, host.Register(point, value))
	release := make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	t.Cleanup(unblock)
	plugin := installNative(t, host, "publisher", frame.Unit{
		Declaration: frame.UnitDeclaration{ID: "main", Profile: frame.NativeGo, Exports: []frame.ExportDeclaration{{Name: "initial", Contract: point.Ref()}}},
		Setup: func(_ context.Context, setup frame.Setup) ([]frame.ExportValue, error) {
			_, err := setup.Cleanup("publication-owner", func() error { <-release; return nil })
			if err != nil {
				return nil, err
			}
			return []frame.ExportValue{frame.Offer("initial", point).Value("initial", "value")}, nil
		},
	})
	grant, err := host.Admission().OpenScope(t.Context(), "publisher-scope")
	testcheck.NoError(t, err)
	running, err := start(t.Context(), host, grant, frame.UnitRef{InstallationID: "publisher", Release: plugin.Revision(), UnitID: "main"})
	testcheck.NoError(t, err)
	t.Cleanup(func() {
		unblock()
		testcheck.Check(t, running.Stop(testContext(t)))
	})
	return host, grant, running, point
}

func TestPublicationRejectsFencedGrantBeforeMetadataPreparation(t *testing.T) {
	host, grant, running, point := scopedPublisher(t)
	host.Admission().FenceScope(grant.ID())
	testcheck.ErrorIs(t, host.Admission().ValidateScope(grant), framehost.ErrFenced, "original grant remained valid")
	prepared := false
	_, err := host.PreparePublication(t.Context(), running.ID(), frame.ExportValue{
		Name: "late", Contract: point.Ref(), Value: "value", Metadata: publicationMetadata(func() { prepared = true }),
	})
	if err == nil || prepared {
		t.Fatalf("revoked publisher reached metadata preparation: prepared=%v error=%v", prepared, err)
	}
}

func TestPublicationRechecksOriginalGrantAfterMetadataPreparation(t *testing.T) {
	previous := runtime.GOMAXPROCS(1)
	defer runtime.GOMAXPROCS(previous)
	host, grant, running, point := scopedPublisher(t)
	prepared := false
	request, err := host.PreparePublication(t.Context(), running.ID(), frame.ExportValue{
		Name: "late", Contract: point.Ref(), Value: "value", Metadata: publicationMetadata(func() {
			prepared = true
			host.Admission().FenceScope(grant.ID())
		}),
	})
	if err == nil || !prepared || request.Valid() {
		t.Fatalf("revoked preparation produced publication authority: prepared=%v request=%v error=%v", prepared, request, err)
	}
}

func preparePublication(t *testing.T, host framehost.Host, instanceID string, value frame.ExportValue) framehost.PublicationRequest {
	t.Helper()
	request, err := host.PreparePublication(t.Context(), instanceID, value)
	testcheck.NoError(t, err)
	return request
}

// A new Use would extend a retirement without end, and a new member would
// outlive the withdrawal that already passed its Point.
func TestDrainingInstanceAdmitsNoNewUseOrPublication(t *testing.T) {
	ctx := testContext(t)
	host := testHost(t, framehost.Config{})
	point, err := frame.NewPoint[string, string]("draining.point", "1")
	testcheck.NoError(t, err)
	testcheck.NoError(t, host.Register(point))
	plugin := installNative(t, host, "publisher", frame.Unit{
		Declaration: frame.UnitDeclaration{ID: "main", Profile: frame.NativeGo, Exports: []frame.ExportDeclaration{{Name: "initial", Contract: point.Ref()}}},
		Setup: func(context.Context, frame.Setup) ([]frame.ExportValue, error) {
			return []frame.ExportValue{frame.Offer("initial", point).Value("metadata", "original")}, nil
		},
	})
	prepared, err := activate(ctx, host, unitRoot(frame.UnitRef{InstallationID: "publisher", Release: plugin.Revision(), UnitID: "main"}))
	testcheck.NoError(t, err)
	instance, err := prepared.RootInstance()
	testcheck.NoError(t, err)
	late := frame.Offer("late", point).Value("metadata", "late")
	request := preparePublication(t, host, instance, late)
	owner, scope := ownerAndScope(t, host)
	accepted, err := host.Acquire(ctx, prepared, framehost.UseConfig{Owner: owner, Scope: scope})
	testcheck.NoError(t, err)
	testcheck.NoError(t, host.RetireInstance(ctx, instance))
	if next, err := host.Acquire(ctx, prepared, framehost.UseConfig{Owner: owner, Scope: scope}); next.Valid() || !errors.Is(err, framehost.ErrStaleBinding) {
		t.Errorf("draining instance admitted another Use: valid=%v error=%v", next.Valid(), err)
	}
	_, err = host.PreparePublication(ctx, instance, late)
	testcheck.ErrorIs(t, err, framehost.ErrStaleBinding, "publication prepared while draining")
	_, err = host.Publish(ctx, request)
	testcheck.ErrorIs(t, err, framehost.ErrStaleBinding, "publication admitted while draining")
	_, err = accepted.Close(ctx)
	testcheck.NoError(t, err)
	testcheck.NoError(t, host.WaitInstanceRetired(ctx, instance))
}

func TestExportNameIsPublicOnceAtATime(t *testing.T) {
	host, _, running, point := scopedPublisher(t)
	request := preparePublication(t, host, running.ID(), frame.Offer("dynamic", point).Value("metadata", "value"))
	first, err := host.Publish(t.Context(), request)
	testcheck.NoError(t, err)
	_, err = host.Publish(t.Context(), request)
	testcheck.ErrorIs(t, err, frame.ErrInvalid, "one export name joined its Point twice")
	testcheck.NoError(t, host.Withdraw(t.Context(), first.ID))
	next, err := host.Publish(t.Context(), request)
	if err != nil || next.ID == first.ID {
		t.Fatalf("republishing did not create a new membership: %+v, %+v, %v", first, next, err)
	}
}

func TestPublicationRequestCannotCrossHosts(t *testing.T) {
	host, _, running, point := scopedPublisher(t)
	request := preparePublication(t, host, running.ID(), frame.Offer("dynamic", point).Value("metadata", "value"))
	other := testHost(t, framehost.Config{})
	_, err := other.Publish(t.Context(), request)
	testcheck.ErrorIs(t, err, frame.ErrInvalid, "another host accepted publication authority")
}
