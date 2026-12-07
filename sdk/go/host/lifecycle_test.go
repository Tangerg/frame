package host_test

import (
	"context"
	"errors"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
	"weak"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go"
	framehost "github.com/Tangerg/frame/sdk/go/host"
)

func TestConcurrentRetirementRequestsShareOriginalWorker(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		host := testHost(t, framehost.Config{})
		var cleanups atomic.Int32
		var original frame.ResourceHandle
		plugin := installNative(t, host, "worker", framehost.Unit{
			Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo},
			Setup: func(_ context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
				var err error
				original, err = setup.Own(frame.Resource{Name: "original execution", Close: func(context.Context) (frame.ReleaseState, error) {
					cleanups.Add(1)
					return frame.ResourceUnconfirmed, nil
				}})
				return nil, err
			},
		})
		grant, err := host.Admission().OpenScope(t.Context(), "worker-owner")
		testcheck.NoError(t, err)
		running, err := host.StartUnit(t.Context(), grant, framehost.UnitRef{InstallationID: "worker", Release: plugin.Revision(), UnitID: "main"})
		testcheck.NoError(t, err)
		canceled, cancel := context.WithCancel(t.Context())
		cancel()
		var requests sync.WaitGroup
		for range 8 {
			requests.Go(func() {
				if err := host.RetireInstance(t.Context(), running.ID()); err != nil {
					t.Errorf("original instance retirement failed: %v", err)
				}
			})
			requests.Go(func() {
				if err := host.Retire(t.Context(), "worker"); err != nil {
					t.Errorf("installation retirement failed: %v", err)
				}
			})
			requests.Go(func() {
				if err := running.Stop(canceled); !errors.Is(err, context.Canceled) {
					t.Errorf("canceled observer replaced the original retirement: %v", err)
				}
			})
			requests.Go(func() { host.Admission().FenceScope(grant.ID()) })
		}
		requests.Wait()
		synctest.Wait()
		testcheck.Equal(t, cleanups.Load(), 1, "overlapping requests repeated or abandoned original cleanup")
		testcheck.ErrorIs(t, host.WaitInstanceRetired(canceled, running.ID()), context.Canceled, "retirement requests invented exit proof")
		testcheck.NoError(t, original.ConfirmReleased(nil))
		if err := host.WaitInstanceRetired(t.Context(), running.ID()); err != nil || cleanups.Load() != 1 {
			t.Fatalf("late proof did not complete one original retirement: cleanups=%d error=%v", cleanups.Load(), err)
		}
	})
}

func TestHostCloseJoinsOriginalChildRetirement(t *testing.T) {
	ctx := testContext(t)
	lifetime := frame.NewLifetime(context.Background())
	canceling, resume := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(resume) })
	defer unblock()
	if _, err := lifetime.Own(frame.Resource{
		Name: "original cancellation",
		Cancel: func(error) {
			close(canceling)
			<-resume
		},
		Close: func(context.Context) (frame.ReleaseState, error) { return frame.ResourceReleased, nil },
	}); err != nil {
		t.Fatal(err)
	}
	host := testHost(t, framehost.Config{Lifetime: lifetime})
	_, watch, err := host.Watch(ctx)
	testcheck.NoError(t, err)
	defer watch.Close()
	cause := errors.New("original application stopped")
	lifetime.Cancel(cause)
	wait, cancel := context.WithCancel(ctx)
	cancel()
	if outcome, err := host.Close(wait); outcome.Released || !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled observer replaced the original close: %+v, %v", outcome, err)
	}
	testcheck.Await(t, ctx, canceling, "canceling")
	unblock()
	if outcome, err := host.Close(ctx); !outcome.Released || err != nil {
		t.Fatalf("original child retirement did not complete: %+v, %v", outcome, err)
	}
	testcheck.ErrorIs(t, watch.Err(), cause, "host originated a second child close reason")
}

func TestHostAdmissionEndsWithItsOriginalLifetime(t *testing.T) {
	for _, closeParent := range []bool{false, true} {
		name := "explicit lifetime close"
		if closeParent {
			name = "parent cancellation"
		}
		t.Run(name, func(t *testing.T) {
			ctx := testContext(t)
			parent, cancel := context.WithCancelCause(context.Background())
			defer cancel(nil)
			lifetime := frame.NewLifetime(parent)
			host := testHost(t, framehost.Config{Lifetime: lifetime})
			point, err := framehost.NewPoint[string, string]("example.host-lifetime", "1")
			testcheck.NoError(t, err)
			testcheck.NoError(t, host.Register(point))
			_, watch, err := host.Watch(ctx, point.Ref())
			testcheck.NoError(t, err)
			defer watch.Close()
			cause := frame.ErrClosed
			if closeParent {
				cause = errors.New("original application stopped")
				cancel(cause)
				select {
				case <-lifetime.Context().Done():
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}
			}
			_, err = lifetime.BeginClose(frame.ErrClosed).WaitReleased(ctx)
			testcheck.NoError(t, err)
			testcheck.ErrorIs(t, host.Register(point), frame.ErrClosed, "closed lifetime admitted a declaration")
			_, err = host.Plan(ctx)
			testcheck.ErrorIs(t, err, frame.ErrClosed, "closed lifetime admitted a plan")
			_, err = host.Activate(ctx)
			testcheck.ErrorIs(t, err, frame.ErrClosed, "closed lifetime admitted activation")
			_, err = host.Snapshot(ctx, point.Ref())
			testcheck.ErrorIs(t, err, frame.ErrClosed, "closed lifetime admitted a snapshot")
			if _, next, err := host.Watch(ctx, point.Ref()); !errors.Is(err, frame.ErrClosed) {
				if next.Valid() {
					next.Close()
				}
				t.Errorf("closed lifetime admitted a watch: %v", err)
			}
			select {
			case change, ok := <-watch.Changes():
				if ok {
					t.Errorf("watch remained open after owner release: %+v", change)
				}
				testcheck.ErrorIs(t, watch.Err(), cause, "watch lost its owner close")
			default:
				t.Error("released lifetime retained an open watch")
			}
		})
	}
}

func TestHostWatchResourceBudgetTracksActualSubscriptions(t *testing.T) {
	ctx := testContext(t)
	lifetime, err := frame.NewLifetimeWithLimits(context.Background(), frame.LifetimeLimits{MaxResources: 1})
	testcheck.NoError(t, err)
	host := testHost(t, framehost.Config{Lifetime: lifetime, Limits: framehost.Limits{MaxWatches: 2}})
	_, watch, err := host.Watch(ctx)
	testcheck.NoError(t, err)
	if snapshot, extra, err := host.Watch(ctx); !errors.Is(err, frame.ErrCapacity) || snapshot != (framehost.Snapshot{}) || extra.Valid() {
		t.Fatalf("watch escaped its lifetime capacity: %v, %v, %v", snapshot, extra, err)
	}
	watch.Close()
	_, replacement, err := host.Watch(ctx)
	testcheck.ErrorIs(t, err, nil, "closed watch retained its resource capacity")
	replacement.Close()
}

func TestNewHostRefusesRetiredLifetime(t *testing.T) {
	ctx := testContext(t)
	lifetime := frame.NewLifetime(context.Background())
	_, err := lifetime.Close(ctx)
	testcheck.NoError(t, err)
	if host, err := framehost.New(ctx, framehost.Config{Lifetime: lifetime}); host.Valid() || !errors.Is(err, frame.ErrClosed) {
		t.Fatalf("retired lifetime created a host: %v, %v", host, err)
	}
}

func TestRetirementRemainsAvailableDuringRecovery(t *testing.T) {
	for _, installation := range []bool{false, true} {
		name := "instance"
		if installation {
			name = "installation"
		}
		t.Run(name, func(t *testing.T) {
			host := testHost(t, framehost.Config{})
			root, cleanups := installCleanupProbe(t, host, "retiring", "original resource")
			_, err := host.ActivateUnit(t.Context(), "", root)
			testcheck.NoError(t, err)
			original := host.Observations()[0].ID
			host.Admission().RequireRecovery(errors.New("storage requires reconciliation"))
			if installation {
				err = host.Retire(t.Context(), root.InstallationID)
			} else {
				err = host.RetireInstance(t.Context(), original)
			}
			testcheck.ErrorIs(t, err, nil, "recovery blocked original retirement")
			testcheck.NoError(t, host.WaitInstanceRetired(testContext(t), original))
			testcheck.Equal(t, cleanups.Load(), 1, "original cleanup count")
			_, err = host.ActivateUnit(t.Context(), "", root)
			testcheck.ErrorIs(t, err, framehost.ErrRecoveryRequired, "retirement reopened new admission")
		})
	}
}

type delayedCancellation struct {
	done    chan struct{}
	deliver chan struct{}
	mu      sync.Mutex
	err     error
	after   []*func()
}

func (*delayedCancellation) Deadline() (time.Time, bool) { return time.Time{}, false }
func (p *delayedCancellation) Done() <-chan struct{}     { return p.done }
func (p *delayedCancellation) Err() error                { p.mu.Lock(); defer p.mu.Unlock(); return p.err }
func (*delayedCancellation) Value(any) any               { return nil }

func (p *delayedCancellation) AfterFunc(callback func()) func() bool {
	p.mu.Lock()
	p.after = append(p.after, &callback)
	p.mu.Unlock()
	return func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		if callback == nil {
			return false
		}
		callback = nil
		return true
	}
}

func (p *delayedCancellation) cancel() {
	p.mu.Lock()
	p.err = context.Canceled
	close(p.done)
	var callbacks []func()
	for _, pending := range p.after {
		if *pending != nil {
			callbacks = append(callbacks, *pending)
			*pending = nil
		}
	}
	p.after = nil
	p.mu.Unlock()
	for _, callback := range callbacks {
		go func() { <-p.deliver; callback() }()
	}
}

func TestParentCancellationFencesAdmissionBeforeNotification(t *testing.T) {
	parent := &delayedCancellation{done: make(chan struct{}), deliver: make(chan struct{})}
	lifetime := frame.NewLifetime(parent)
	host, err := framehost.New(context.Background(), framehost.Config{Lifetime: lifetime})
	testcheck.NoError(t, err)
	work, err := lifetime.Enter(t.Context())
	testcheck.NoError(t, err)
	parent.cancel()
	if extra, err := lifetime.Enter(t.Context()); !errors.Is(err, frame.ErrClosed) {
		if extra.Valid() {
			extra.Finish()
		}
		t.Errorf("parent cancellation admitted new work: %v", err)
	}
	_, err = lifetime.Own(frame.Resource{Name: "new resource", Close: func(context.Context) (frame.ReleaseState, error) {
		return frame.ResourceReleased, nil
	}})
	testcheck.ErrorIs(t, err, frame.ErrClosed, "parent cancellation admitted a new resource")
	contract, err := framehost.NewContract[string]("parent.cancellation", "1")
	testcheck.NoError(t, err)
	testcheck.ErrorIs(t, host.Register(contract), frame.ErrClosed, "parent cancellation admitted a new contract")
	var canceled, released atomic.Int64
	_, err = work.Own(frame.Resource{
		Name:   "original work resource",
		Cancel: func(error) { canceled.Add(1) },
		Close: func(context.Context) (frame.ReleaseState, error) {
			released.Add(1)
			return frame.ResourceReleased, nil
		},
	})
	testcheck.ErrorIs(t, err, nil, "original work lost its resource ownership")
	close(parent.deliver)
	work.Finish()
	if outcome, err := host.Close(testContext(t)); err != nil || !outcome.Released {
		t.Fatalf("parent retirement did not join original work: %+v, %v", outcome, err)
	}
	if canceled.Load() != 1 || released.Load() != 1 {
		t.Fatalf("original resource cancellation=%d, release=%d", canceled.Load(), released.Load())
	}
}

func TestOriginalParentCauseSurvivesDelayedNotification(t *testing.T) {
	parent := &delayedCancellation{done: make(chan struct{}), deliver: make(chan struct{})}
	owner := frame.NewLifetime(parent)
	work, err := owner.Enter(testContext(t))
	testcheck.NoError(t, err)
	defer func() {
		close(parent.deliver)
		work.Finish()
		if outcome, err := owner.Close(testContext(t)); !outcome.Released || err != nil {
			t.Errorf("original close: %+v, %v", outcome, err)
		}
	}()
	original := owner.Context()
	parent.cancel()
	owner.BeginClose(frame.ErrClosed)
	if !errors.Is(context.Cause(original), context.Canceled) || !errors.Is(context.Cause(work.Context()), context.Canceled) {
		t.Fatalf("a queued notification replaced the parent cause: context=%v work=%v", context.Cause(original), context.Cause(work.Context()))
	}
}

type cleanupCause struct{ payload *retainedPayload }

func (*cleanupCause) Error() string { return "original cleanup failure" }

func TestLocalClosePreservesCauseAndTerminalObservationIsBounded(t *testing.T) {
	owner := frame.NewLifetime(context.Background())
	original := &cleanupCause{}
	_, err := owner.Own(frame.Resource{Name: "resource", Close: func(context.Context) (frame.ReleaseState, error) { return frame.ResourceReleased, original }})
	testcheck.NoError(t, err)
	outcome, err := owner.Close(testContext(t))
	var typed *cleanupCause
	if !outcome.Released || !errors.Is(err, original) || !errors.As(err, &typed) || typed != original || !errors.Is(err, frame.ErrCloseFailed) {
		t.Fatalf("local close lost its cause: %+v, %v", outcome, err)
	}
	for _, observe := range []func(context.Context) (frame.CloseOutcome, error){owner.Close, owner.BeginClose(frame.ErrClosed).WaitReleased} {
		observed, err := observe(testContext(t))
		if !observed.Released || !errors.Is(err, frame.ErrCloseFailed) || errors.Is(err, original) || len(observed.Failures) != 1 || observed.Failures[0].Detail != original.Error() {
			t.Fatalf("terminal observation retained or reconstructed a cause: %+v, %v", observed, err)
		}
	}
}

func TestCloseCausesFollowLateProofWithoutAnotherOwner(t *testing.T) {
	owner := frame.NewLifetime(context.Background())
	causes := owner.ObserveCloseCauses()
	testcheck.Equal(t, owner.ObserveCloseCauses(), causes, "lifetime created a competing cause observation")
	initial, proof := errors.New("initial cleanup failure"), errors.New("late proof diagnostic")
	resource, err := owner.Own(frame.Resource{Name: "original", Close: func(context.Context) (frame.ReleaseState, error) { return frame.ResourceUnconfirmed, initial }})
	testcheck.NoError(t, err)
	closing := owner.BeginClose(frame.ErrClosed)
	first, err := closing.Wait(testContext(t))
	if first.Released || !errors.Is(err, frame.ErrUnconfirmedRelease) || !errors.Is(causes.Err(), initial) {
		t.Fatalf("missing original failure: %+v, %v", first, err)
	}
	testcheck.NoError(t, resource.ConfirmReleased(proof))
	last, err := closing.WaitReleased(testContext(t))
	if !last.Released || last.ID != first.ID || !errors.Is(err, frame.ErrCloseFailed) || !errors.Is(causes.Err(), initial) || !errors.Is(causes.Err(), proof) {
		t.Fatalf("late proof replaced original cause observation: %+v, %v", last, err)
	}
}

func releasedCausePayload(t *testing.T) (frame.Close, weak.Pointer[retainedPayload]) {
	t.Helper()
	owner := frame.NewLifetime(context.Background())
	causes := owner.ObserveCloseCauses()
	payload := new(retainedPayload)
	original := &cleanupCause{payload: payload}
	_, err := owner.Own(frame.Resource{Name: "payload", Close: func(context.Context) (frame.ReleaseState, error) { return frame.ResourceReleased, original }})
	testcheck.NoError(t, err)
	closing := owner.BeginClose(frame.ErrClosed)
	if outcome, err := closing.WaitReleased(testContext(t)); !outcome.Released || !errors.Is(err, frame.ErrCloseFailed) || !errors.Is(causes.Err(), original) {
		t.Fatalf("close: %+v, %v", outcome, err)
	}
	return closing, weak.Make(payload)
}

func TestTerminalCloseDoesNotRetainDiscardedCauseObservation(t *testing.T) {
	closing, payload := releasedCausePayload(t)
	awaitCollected(t, payload)
	if outcome, err := closing.Wait(testContext(t)); !outcome.Released || !errors.Is(err, frame.ErrCloseFailed) {
		t.Fatalf("terminal report: %+v, %v", outcome, err)
	}
	runtime.KeepAlive(closing)
}

func TestHostClosePreservesNestedResourceCause(t *testing.T) {
	ctx := testContext(t)
	host, err := framehost.New(context.Background(), framehost.Config{})
	testcheck.NoError(t, err)
	original := &cleanupCause{}
	plugin := installNative(t, host, "failure", framehost.Unit{Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo}, Setup: func(_ context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
		_, err := setup.Own(frame.Resource{Name: "plugin resource", Close: func(context.Context) (frame.ReleaseState, error) { return frame.ResourceReleased, original }})
		return nil, err
	}})
	_, err = host.ActivateUnit(ctx, "", framehost.UnitRef{InstallationID: "failure", Release: plugin.Revision(), UnitID: "main"})
	testcheck.NoError(t, err)
	outcome, err := host.Close(ctx)
	if !outcome.Released || !errors.Is(err, original) || !errors.Is(err, frame.ErrCloseFailed) {
		t.Fatalf("host dropped nested resource cause: %+v, %v", outcome, err)
	}
}

func TestNestedUseClosePreservesEachOriginalCauseOnce(t *testing.T) {
	ctx := testContext(t)
	host, err := framehost.New(context.Background(), framehost.Config{})
	testcheck.NoError(t, err)
	t.Cleanup(func() {
		if outcome, err := host.Close(testContext(t)); !outcome.Released {
			t.Errorf("host close: %+v, %v", outcome, err)
		}
	})
	plugin := installNative(t, host, "nested", framehost.Unit{Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo}, Setup: func(context.Context, framehost.Setup) ([]framehost.ExportValue, error) { return nil, nil }})
	unit := framehost.UnitRef{InstallationID: "nested", Release: plugin.Revision(), UnitID: "main"}
	owner := frame.NewLifetime(context.Background())
	t.Cleanup(func() {
		if outcome, err := owner.Close(testContext(t)); !outcome.Released {
			t.Errorf("owner close: %+v, %v", outcome, err)
		}
	})
	scope, err := host.Admission().OpenScope(ctx, "nested-consumer")
	testcheck.NoError(t, err)
	root, err := host.AcquireUnit(ctx, "", unit, framehost.UseConfig{Owner: owner, Scope: scope})
	testcheck.NoError(t, err)
	plan, err := host.PlanUnit(ctx, root.Realm(), unit, nil)
	testcheck.NoError(t, err)
	deepest := root
	for range 8 {
		deepest, err = host.AcquireChild(ctx, deepest, plan)
		testcheck.NoError(t, err)
	}
	original := &cleanupCause{}
	_, err = deepest.Lifetime().Own(frame.Resource{Name: "deep resource", Close: func(context.Context) (frame.ReleaseState, error) { return frame.ResourceReleased, original }})
	testcheck.NoError(t, err)
	outcome, err := root.Close(ctx)
	if !outcome.Released || !errors.Is(err, original) || strings.Count(err.Error(), original.Error()) != 1 {
		t.Fatalf("nested close duplicated or lost original cause: %+v, %v", outcome, err)
	}
}

func TestCancellationPanicDoesNotAbandonOriginalRetirement(t *testing.T) {
	lifetime := frame.NewLifetime(context.Background())
	var canceled, closed atomic.Int64
	for _, resource := range []frame.Resource{
		{Name: "interrupted cancellation", Cancel: func(error) { panic("cancellation interrupted") }, Close: func(context.Context) (frame.ReleaseState, error) {
			closed.Add(1)
			return frame.ResourceReleased, nil
		}},
		{Name: "remaining cancellation", Cancel: func(error) { canceled.Add(1) }, Close: func(context.Context) (frame.ReleaseState, error) {
			closed.Add(1)
			return frame.ResourceReleased, nil
		}},
	} {
		_, err := lifetime.Own(resource)
		testcheck.NoError(t, err)
	}
	outcome, err := lifetime.Close(testContext(t))
	if !outcome.Released || !errors.Is(err, frame.ErrCloseFailed) || canceled.Load() != 1 || closed.Load() != 2 {
		t.Fatalf("interrupted cancellation abandoned retirement: %+v, error=%v, canceled=%d, closed=%d", outcome, err, canceled.Load(), closed.Load())
	}
}

func TestCleanupPanicSettlesWithoutInventingReleaseProof(t *testing.T) {
	lifetime := frame.NewLifetime(context.Background())
	var calls atomic.Int64
	resource, err := lifetime.Own(frame.Resource{Name: "interrupted cleanup", Close: func(context.Context) (frame.ReleaseState, error) {
		calls.Add(1)
		panic("cleanup interrupted")
	}})
	testcheck.NoError(t, err)
	closing := lifetime.BeginClose(frame.ErrClosed)
	outcome, err := closing.Wait(testContext(t))
	if outcome.Released || !errors.Is(err, frame.ErrUnconfirmedRelease) || !errors.Is(err, frame.ErrCloseFailed) {
		t.Fatalf("ended cleanup did not settle as unconfirmed: %+v, %v", outcome, err)
	}
	testcheck.NoError(t, resource.ConfirmReleased(nil))
	outcome, err = closing.WaitReleased(testContext(t))
	if !outcome.Released || calls.Load() != 1 || !errors.Is(err, frame.ErrCloseFailed) {
		t.Fatalf("original release proof could not finish cleanup: %+v, %v, calls=%d", outcome, err, calls.Load())
	}
}

func TestResourcePanicRetainsOriginalErrorCause(t *testing.T) {
	for _, phase := range []string{"cancel", "close"} {
		t.Run(phase, func(t *testing.T) {
			original := errors.New("original resource failure")
			lifetime := frame.NewLifetime(context.Background())
			resource := frame.Resource{Name: "original", Close: func(context.Context) (frame.ReleaseState, error) {
				return frame.ResourceReleased, nil
			}}
			if phase == "cancel" {
				resource.Cancel = func(error) { panic(original) }
			} else {
				resource.Close = func(context.Context) (frame.ReleaseState, error) { panic(original) }
			}
			handle, err := lifetime.Own(resource)
			testcheck.NoError(t, err)
			_, err = lifetime.Close(testContext(t))
			if !errors.Is(err, original) {
				t.Errorf("%s panic lost its original cause: %v", phase, err)
			}
			testcheck.NoError(t, handle.ConfirmReleased(nil))
			_, _ = lifetime.BeginClose(frame.ErrClosed).WaitReleased(testContext(t))
		})
	}
}

func TestPreparationPanicRetainsOriginalErrorCause(t *testing.T) {
	for _, phase := range []string{"setup", "activation"} {
		t.Run(phase, func(t *testing.T) {
			host := testHost(t, framehost.Config{})
			original := errors.New("original preparation failure")
			var closed atomic.Int64
			plugin := installNative(t, host, phase, framehost.Unit{
				Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo},
				Setup: func(_ context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
					if _, err := setup.Cleanup("original resource", func() error { closed.Add(1); return nil }); err != nil {
						return nil, err
					}
					if phase == "activation" {
						return nil, setup.OnActivate(func(context.Context) error { panic(original) })
					}
					panic(original)
				},
			})
			_, err := host.ActivateUnit(testContext(t), "", framehost.UnitRef{InstallationID: framehost.InstallationID(phase), Release: plugin.Revision(), UnitID: "main"})
			if !errors.Is(err, original) {
				t.Fatalf("%s panic lost its original cause: %v", phase, err)
			}
			testcheck.NoError(t, host.WaitRetired(testContext(t), framehost.InstallationID(phase)))
			testcheck.Equal(t, closed.Load(), 1, "interrupted preparation retained its original resource")
		})
	}
}

func TestAbandonedPreparationSettlesItsOriginalInstance(t *testing.T) {
	for _, phase := range []string{"setup", "activation"} {
		t.Run(phase, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				host := testHost(t, framehost.Config{})
				cleanup := make(chan struct{}, 1)
				plugin := installNative(t, host, "worker", framehost.Unit{
					Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo},
					Setup: func(_ context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
						if _, err := setup.Cleanup("original resource", func() error {
							cleanup <- struct{}{}
							return nil
						}); err != nil {
							return nil, err
						}
						if phase == "setup" {
							runtime.Goexit()
						}
						return nil, setup.OnActivate(func(context.Context) error {
							runtime.Goexit()
							return nil
						})
					},
				})
				ctx, cancel := context.WithTimeout(t.Context(), time.Second)
				defer cancel()
				_, err := host.ActivateUnit(ctx, "", framehost.UnitRef{InstallationID: "worker", Release: plugin.Revision(), UnitID: "main"})
				testcheck.ErrorIs(t, err, frame.ErrCallbackExited, "callback exit did not conclude preparation")
				testcheck.NoError(t, ctx.Err())
				testcheck.Await(t, ctx, cleanup, "the original instance did not release its resource")
			})
		})
	}
}
