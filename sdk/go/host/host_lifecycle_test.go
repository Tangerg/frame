package host_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"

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
		if cleanups.Load() != 1 {
			t.Errorf("overlapping requests repeated or abandoned original cleanup: %d", cleanups.Load())
		}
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
	select {
	case <-canceling:
	case <-ctx.Done():
		t.Fatal(context.Cause(ctx))
	}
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
	if err != nil {
		t.Fatalf("closed watch retained its resource capacity: %v", err)
	}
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
			if err != nil {
				t.Fatalf("recovery blocked original retirement: %v", err)
			}
			testcheck.NoError(t, host.WaitInstanceRetired(testContext(t), original))
			if cleanups.Load() != 1 {
				t.Fatalf("original cleanup count = %d", cleanups.Load())
			}
			_, err = host.ActivateUnit(t.Context(), "", root)
			testcheck.ErrorIs(t, err, framehost.ErrRecoveryRequired, "retirement reopened new admission")
		})
	}
}
