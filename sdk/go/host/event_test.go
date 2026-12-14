package host_test

import (
	"context"
	"errors"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"weak"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	"github.com/Tangerg/frame/sdk/go/value"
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
		testcheck.Equal(t, payload, &value, "native payload was serialized")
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
	host := testHost(t, framehost.Config{Limits: framehost.Limits{WatchBuffer: 1, MaxWatches: 2}})
	point, _ := framehost.NewPoint[string, string]("example.watch", "1")
	other, _ := framehost.NewPoint[string, string]("example.other-watch", "1")
	testcheck.NoError(t, host.Register(point, other))
	var setup framehost.Setup
	plugin := installNative(t, host, "watch", framehost.Unit{
		Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo, Exports: []framehost.ExportDeclaration{
			{Name: "initial", Contract: point.Ref()}, {Name: "other", Contract: other.Ref()},
		}},
		Setup: func(_ context.Context, s framehost.Setup) ([]framehost.ExportValue, error) {
			setup = s
			return []framehost.ExportValue{
				framehost.Offer("initial", point).Value("initial", "initial"),
				framehost.Offer("other", other).Value("other", "other"),
			}, nil
		},
	})
	_, err := host.Activate(ctx, source("watch", plugin, "main", "initial", point.Ref()))
	testcheck.NoError(t, err)
	initial, watch, err := host.Watch(ctx, point.Ref(), other.Ref())
	testcheck.NoError(t, err)
	_, unrelated, err := host.Watch(ctx, other.Ref())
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
	_, replacement, err := host.Watch(ctx, other.Ref())
	testcheck.NoError(t, err)
	result, err := host.Publish(ctx, "other-change", preparePublication(t, host, setup.InstanceID(), framehost.Offer("changed", other).Value("changed", "changed")))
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
	copied := use
	route, err := fixture.host.NewEventRoute(ctx, use, copied, fixture.source, fixture.receiver)
	testcheck.ErrorIs(t, err, nil, "one participant needed more than its remaining resource")
	_, err = fixture.host.NewEventRoute(ctx, use, copied, fixture.source, fixture.receiver)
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
	testcheck.ErrorIs(t, f.host.ValidateEventRoute(ctx, original), nil, "copy lost its original authority")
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
	_, err = f.host.NewEventRoute(ctx, next, next, f.source, f.receiver)
	testcheck.ErrorIs(t, err, nil, "overwritten handle retained Host capacity")
	if result, err := next.Close(ctx); err != nil || !result.Released {
		t.Fatalf("next Use did not release: %+v, %v", result, err)
	}
}

func TestPublicationPreparationCancelsItsAdmissionWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		host := testHost(t, framehost.Config{})
		point := metadataTestPoint[string](t, host)
		var instance string
		plugin := installNative(t, host, "provider", framehost.Unit{
			Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo, Exports: []framehost.ExportDeclaration{{Name: "member", Contract: point.Ref()}}},
			Setup: func(_ context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
				instance = setup.InstanceID()
				return []framehost.ExportValue{framehost.Offer("member", point).Value("original", "value")}, nil
			},
		})
		_, err := host.Activate(t.Context(), source("provider", plugin, "main", "member", point.Ref()))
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
			_, err := host.PreparePublication(ctx, instance, framehost.Offer("dynamic", point).Value("next", "value"))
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
			business := framehost.UseOwner{ID: "consumer.documents", Held: func(_ context.Context, id framehost.InstallationID) ([]value.Digest, error) {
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
			point, _ := framehost.NewPoint[string, string]("example.binding.inputs", "1")
			service, _ := framehost.NewContract[string]("example.binding.output", "1")
			testcheck.NoError(t, host.Register(point, service))
			var providerID string
			provider := installNative(t, host, "provider", framehost.Unit{
				Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo, Exports: []framehost.ExportDeclaration{{Name: "input", Contract: point.Ref()}}},
				Setup: func(_ context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
					providerID = setup.InstanceID()
					return []framehost.ExportValue{framehost.Offer("input", point).Value("original", "original-value")}, nil
				},
			})
			providerSource := source("provider", provider, "main", "input", point.Ref())
			_, err := host.Activate(ctx, providerSource)
			testcheck.NoError(t, err)
			var setups atomic.Int64
			plugins := []*framehost.Plugin{provider}
			root := providerSource
			for _, id := range []string{"consumer", "downstream"}[:depth] {
				dependency := root
				consumer := installNative(t, host, id, framehost.Unit{
					Declaration: framehost.UnitDeclaration{
						ID: "main", Profile: framehost.NativeGo,
						Imports: []framehost.ImportDeclaration{{Slot: "input", Contract: dependency.Contract, Fixed: []framehost.ExportRef{dependency}}}, Exports: []framehost.ExportDeclaration{{Name: "output", Contract: service.Ref()}},
					},
					Setup: func(_ context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
						setups.Add(1)
						inputs, err := setup.Imports("input")
						if err != nil {
							return nil, err
						}
						return []framehost.ExportValue{framehost.Export("output", service).Value(inputs[0].Value.(string))}, nil
					},
				})
				plugins = append(plugins, consumer)
				root = source(id, consumer, "main", "output", service.Ref())
			}
			plan, err := host.Plan(ctx, root)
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
			snapshot, err := host.Snapshot(ctx, point.Ref())
			testcheck.NoError(t, err)
			candidates, err := framehost.Candidates(snapshot, point)
			if err != nil || len(candidates) != 1 {
				t.Fatalf("original candidate: %v, %v", candidates, err)
			}
			testcheck.NoError(t, host.Withdraw(ctx, candidates[0].ID()))
			_, err = host.Publish(ctx, "replacement", preparePublication(t, host, providerID, framehost.Offer("input", point).Value("dynamic", "dynamic-value")))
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
			for _, id := range []framehost.InstallationID{"provider", "consumer", "downstream"}[:depth+1] {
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
	point, _ := framehost.NewPoint[string, string]("example.slow.inputs", "1")
	service, _ := framehost.NewContract[string]("example.slow.output", "1")
	testcheck.NoError(t, host.Register(point, service))
	var providerID string
	provider := installNative(t, host, "provider", framehost.Unit{
		Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo, Exports: []framehost.ExportDeclaration{{Name: "input", Contract: point.Ref()}}},
		Setup: func(_ context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
			providerID = setup.InstanceID()
			return []framehost.ExportValue{framehost.Offer("input", point).Value("original", "original-value")}, nil
		},
	})
	dependency := source("provider", provider, "main", "input", point.Ref())
	entered, resume := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(resume) })
	defer unblock()
	consumer := installNative(t, host, "consumer", framehost.Unit{
		Declaration: framehost.UnitDeclaration{
			ID: "main", Profile: framehost.NativeGo,
			Imports: []framehost.ImportDeclaration{{Slot: "input", Contract: point.Ref(), Fixed: []framehost.ExportRef{dependency}}}, Exports: []framehost.ExportDeclaration{{Name: "output", Contract: service.Ref()}},
		},
		Setup: func(ctx context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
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
			return []framehost.ExportValue{framehost.Export("output", service).Value(inputs[0].Value.(string))}, nil
		},
	})
	root := source("consumer", consumer, "main", "output", service.Ref())
	finished := make(chan error, 1)
	go func() { _, err := host.Activate(ctx, root); finished <- err }()
	testcheck.Await(t, ctx, entered, "entered")
	snapshot, err := host.Snapshot(ctx, point.Ref())
	testcheck.NoError(t, err)
	candidates, err := framehost.Candidates(snapshot, point)
	if err != nil || len(candidates) != 1 {
		t.Fatalf("original candidate: %v, %v", candidates, err)
	}
	testcheck.NoError(t, host.Withdraw(ctx, candidates[0].ID()))
	_, err = host.Publish(ctx, "replacement", preparePublication(t, host, providerID, framehost.Offer("input", point).Value("dynamic", "dynamic-value")))
	testcheck.NoError(t, err)
	unblock()
	testcheck.ErrorIs(t, <-finished, framehost.ErrUnavailable, "slow setup outlived its original export admission")
}

func TestSetupDeclarationOwnsExportReconstruction(t *testing.T) {
	host := testHost(t, framehost.Config{})
	service, err := framehost.NewContract[string]("example.reconstruction.service", "1")
	testcheck.NoError(t, err)
	point, err := framehost.NewPoint[string, string]("example.reconstruction.point", "1")
	testcheck.NoError(t, err)
	testcheck.NoError(t, host.Register(service, point))
	plugin := installNative(t, host, "provider", framehost.Unit{
		Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo, Exports: []framehost.ExportDeclaration{{Name: "service", Contract: service.Ref()}, {Name: "declared", Contract: point.Ref()}}},
		Setup: func(context.Context, framehost.Setup) ([]framehost.ExportValue, error) {
			return []framehost.ExportValue{
				{Name: "service", Contract: service.Ref(), Value: "service value"},
				{Name: "declared", Contract: point.Ref(), Metadata: "declared metadata", Value: "declared value"},
				{Name: "dynamic", Contract: point.Ref(), Metadata: "dynamic metadata", Value: "dynamic value"},
			}, nil
		},
	})
	_, err = host.ActivateUnit(t.Context(), "", framehost.UnitRef{InstallationID: "provider", Release: plugin.Revision(), UnitID: "main"})
	testcheck.NoError(t, err)
	owner, scope := ownerAndScope(t, host)
	config := framehost.UseConfig{Owner: owner, Scope: scope}
	for _, test := range []struct {
		name     string
		contract framehost.ContractRef
		declared bool
	}{
		{name: "service", contract: service.Ref(), declared: true},
		{name: "declared", contract: point.Ref(), declared: true},
		{name: "dynamic", contract: point.Ref()},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := source("provider", plugin, "main", test.name, test.contract)
			if test.declared {
				plan, err := host.Plan(t.Context(), root)
				testcheck.NoError(t, err)
				_, err = plan.Snapshot()
				testcheck.ErrorIs(t, err, nil, "declared plan cannot reconstruct its slot")
				use, err := host.Acquire(t.Context(), plan, config)
				testcheck.ErrorIs(t, err, nil, "exact acquisition lost the declared slot")
				_, err = use.Close(t.Context())
				testcheck.NoError(t, err)
			}
			snapshot, err := host.Snapshot(t.Context(), test.contract)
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

func (m blockedPublicationMetadata) MarshalJSON() ([]byte, error) {
	if m.entered != nil {
		close(m.entered)
		<-m.resume
	}
	return m.JSON.MarshalJSON()
}

func TestPublicationPreparationRetainsItsInstanceUntilCallbackReturns(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		host := testHost(t, framehost.Config{})
		point := metadataTestPoint[blockedPublicationMetadata](t, host)
		encoded, err := value.ParseJSON([]byte(`"metadata"`))
		testcheck.NoError(t, err)
		var instance string
		cleaned := make(chan struct{})
		plugin := installNative(t, host, "publisher", framehost.Unit{
			Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo, Exports: []framehost.ExportDeclaration{{Name: "member", Contract: point.Ref()}}},
			Setup: func(_ context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
				instance = setup.InstanceID()
				if _, err := setup.Cleanup("original provider", func() error { close(cleaned); return nil }); err != nil {
					return nil, err
				}
				return []framehost.ExportValue{framehost.Offer("member", point).Value(blockedPublicationMetadata{JSON: encoded}, "value")}, nil
			},
		})
		_, err = host.Activate(t.Context(), source("publisher", plugin, "main", "member", point.Ref()))
		testcheck.NoError(t, err)
		entered, resume := make(chan struct{}), make(chan struct{})
		finished := make(chan error, 1)
		go func() {
			request, err := host.PreparePublication(t.Context(), instance, framehost.Offer("dynamic", point).Value(blockedPublicationMetadata{JSON: encoded, entered: entered, resume: resume}, "value"))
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
	t.Cleanup(func() { testcheck.Check(t, running.Stop(testContext(t))) })
	_, err = host.Publish(ctx, "publish", preparePublication(t, host, running.ID(), offer("dynamic")))
	testcheck.NoError(t, err)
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
		t.Run(name, func(t *testing.T) { testcheck.Collected(t, ref, "a withdrawn payload") })
	}
	runtime.KeepAlive(host)
}

type publicationMetadata func()

func (m publicationMetadata) MarshalJSON() ([]byte, error) {
	m()
	return []byte(`"metadata"`), nil
}

func scopedPublisher(t *testing.T) (framehost.Host, framehost.ScopeGrant, framehost.RunningUnit, framehost.Point[string, string]) {
	t.Helper()
	host := testHost(t, framehost.Config{})
	descriptor := []byte(`{"protocol":"publication-test"}`)
	value, err := framehost.NewDescriptorContract[string]("publication.value", "1", descriptor)
	testcheck.NoError(t, err)
	point, err := framehost.NewPortablePoint[string]("publication.point", "1", []byte(`{"type":"string"}`), value)
	testcheck.NoError(t, err)
	testcheck.NoError(t, host.Register(point, value))
	release := make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	t.Cleanup(unblock)
	plugin := installNative(t, host, "publisher", framehost.Unit{
		Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo, Exports: []framehost.ExportDeclaration{{Name: "initial", Contract: point.Ref()}}},
		Setup: func(_ context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
			_, err := setup.Cleanup("publication-owner", func() error { <-release; return nil })
			if err != nil {
				return nil, err
			}
			return []framehost.ExportValue{framehost.Offer("initial", point).Value("initial", "value")}, nil
		},
	})
	grant, err := host.Admission().OpenScope(t.Context(), "publisher-scope")
	testcheck.NoError(t, err)
	running, err := host.StartUnit(t.Context(), grant, framehost.UnitRef{InstallationID: "publisher", Release: plugin.Revision(), UnitID: "main"})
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
	_, err := host.PreparePublication(t.Context(), running.ID(), framehost.ExportValue{
		Name: "late", Contract: point.Ref(), Value: "value", Metadata: publicationMetadata(func() { prepared = true }),
	})
	if err == nil || prepared {
		t.Fatalf("revoked publisher reached metadata preparation: prepared=%v error=%v", prepared, err)
	}
	_, err = host.Publication(running.ID(), "revoked-publication")
	testcheck.ErrorIs(t, err, framehost.ErrUnavailable, "revoked publisher retained a publication")
}

func TestPublicationRechecksOriginalGrantAfterMetadataPreparation(t *testing.T) {
	previous := runtime.GOMAXPROCS(1)
	defer runtime.GOMAXPROCS(previous)
	host, grant, running, point := scopedPublisher(t)
	prepared := false
	request, err := host.PreparePublication(t.Context(), running.ID(), framehost.ExportValue{
		Name: "late", Contract: point.Ref(), Value: "value", Metadata: publicationMetadata(func() {
			prepared = true
			host.Admission().FenceScope(grant.ID())
		}),
	})
	if err == nil || !prepared || request.Valid() {
		t.Fatalf("revoked preparation produced publication authority: prepared=%v request=%v error=%v", prepared, request, err)
	}
	_, err = host.Publication(running.ID(), "revoked-during-preparation")
	testcheck.ErrorIs(t, err, framehost.ErrUnavailable, "late publication entered the catalog")
}

func preparePublication(t *testing.T, host framehost.Host, instanceID string, value framehost.ExportValue) framehost.PublicationRequest {
	t.Helper()
	request, err := host.PreparePublication(t.Context(), instanceID, value)
	testcheck.NoError(t, err)
	return request
}

func TestPublicationReplayRetainsItsOriginalIdentity(t *testing.T) {
	host, _, running, point := scopedPublisher(t)
	value := framehost.Offer("dynamic", point).Value("metadata", "value")
	request := preparePublication(t, host, running.ID(), value)
	first, err := host.Publish(t.Context(), "original", request)
	testcheck.NoError(t, err)
	copied := request
	if replayed, err := host.Publish(t.Context(), "original", copied); err != nil || replayed != first {
		t.Fatalf("copied request replaced its original prepared value: %+v, %v", replayed, err)
	}
	value.Value = "mutated after preparation"
	value.Metadata = "mutated after preparation"
	replayed, err := host.Publish(t.Context(), "original", request)
	if err != nil || replayed != first {
		t.Fatalf("replay replaced its original publication: first=%+v replay=%+v error=%v", first, replayed, err)
	}
	for _, replacement := range []framehost.ExportValue{
		framehost.Offer("dynamic", point).Value("different", "value"),
		framehost.Offer("dynamic", point).Value("metadata", "another implementation"),
		framehost.Offer("dynamic", point).Value("metadata", "value"),
	} {
		other := preparePublication(t, host, running.ID(), replacement)
		_, err := host.Publish(t.Context(), "original", other)
		testcheck.ErrorIs(t, err, framehost.ErrStaleBinding, "publication identity accepted a different request")
	}
	testcheck.NoError(t, host.Withdraw(t.Context(), first.ID))
	_, err = host.Publish(t.Context(), "original", request)
	testcheck.ErrorIs(t, err, framehost.ErrStaleBinding, "withdrawn original was republished by replay")
	next, err := host.Publish(t.Context(), "new-membership", request)
	if err != nil || next.ID == first.ID {
		t.Fatalf("new operation reused a withdrawn membership: %+v, %v", next, err)
	}
}

func TestPublicationRequestCannotCrossHosts(t *testing.T) {
	host, _, running, point := scopedPublisher(t)
	request := preparePublication(t, host, running.ID(), framehost.Offer("dynamic", point).Value("metadata", "value"))
	other := testHost(t, framehost.Config{})
	_, err := other.Publish(t.Context(), "foreign", request)
	testcheck.ErrorIs(t, err, frame.ErrInvalid, "another host accepted publication authority")
}
