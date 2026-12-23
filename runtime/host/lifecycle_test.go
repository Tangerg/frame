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

	"github.com/Tangerg/frame/internal/testcheck"
	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/sdk/go"
)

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
	_, watch, err := host.Watch(ctx, "")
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
			point, err := frame.NewPoint[string, string]("example.host-lifetime", "1")
			testcheck.NoError(t, err)
			testcheck.NoError(t, host.Register(point))
			_, watch, err := host.Watch(ctx, "", point.Ref())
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
			_, err = host.Plan(ctx, exportRoots())
			testcheck.ErrorIs(t, err, frame.ErrClosed, "closed lifetime admitted a plan")
			_, err = activate(ctx, host, exportRoots())
			testcheck.ErrorIs(t, err, frame.ErrClosed, "closed lifetime admitted activation")
			_, err = host.Snapshot(ctx, "", point.Ref())
			testcheck.ErrorIs(t, err, frame.ErrClosed, "closed lifetime admitted a snapshot")
			if _, next, err := host.Watch(ctx, "", point.Ref()); !errors.Is(err, frame.ErrClosed) {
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
			if next, err := framehost.New(ctx, framehost.Config{Lifetime: lifetime}); next.Valid() || !errors.Is(err, frame.ErrClosed) {
				t.Errorf("retired lifetime created a host: %v", err)
			}
		})
	}
}

func TestHostWatchResourceBudgetTracksActualSubscriptions(t *testing.T) {
	ctx := testContext(t)
	lifetime, err := frame.NewLifetimeWithLimits(context.Background(), frame.LifetimeLimits{MaxResources: 1})
	testcheck.NoError(t, err)
	host := testHost(t, framehost.Config{Lifetime: lifetime, Limits: framehost.Limits{MaxWatches: 2}})
	_, watch, err := host.Watch(ctx, "")
	testcheck.NoError(t, err)
	if snapshot, extra, err := host.Watch(ctx, ""); !errors.Is(err, frame.ErrCapacity) || snapshot != (framehost.Snapshot{}) || extra.Valid() {
		t.Fatalf("watch escaped its lifetime capacity: %v, %v, %v", snapshot, extra, err)
	}
	watch.Close()
	_, replacement, err := host.Watch(ctx, "")
	testcheck.ErrorIs(t, err, nil, "closed watch retained its resource capacity")
	replacement.Close()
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
			_, err := activate(t.Context(), host, unitRoot(root))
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
			_, err = activate(t.Context(), host, unitRoot(root))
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
	contract, err := frame.NewContract[string]("parent.cancellation", "1")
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
	lifetime.BeginClose(frame.ErrClosed)
	if !errors.Is(context.Cause(lifetime.Context()), context.Canceled) || !errors.Is(context.Cause(work.Context()), context.Canceled) {
		t.Fatalf("a queued notification replaced the parent cause: %v", context.Cause(work.Context()))
	}
	close(parent.deliver)
	work.Finish()
	if outcome, err := host.Close(testContext(t)); err != nil || !outcome.Released {
		t.Fatalf("parent retirement did not join original work: %+v, %v", outcome, err)
	}
	if canceled.Load() != 1 || released.Load() != 1 {
		t.Fatalf("original resource cancellation=%d, release=%d", canceled.Load(), released.Load())
	}
}

type cleanupCause struct{ payload *retainedPayload }

func (*cleanupCause) Error() string { return "original cleanup failure" }

func TestHostClosePreservesNestedResourceCause(t *testing.T) {
	ctx := testContext(t)
	host, err := framehost.New(context.Background(), framehost.Config{})
	testcheck.NoError(t, err)
	original := &cleanupCause{}
	plugin := installNative(t, host, "failure", frame.Unit{Declaration: frame.UnitDeclaration{ID: "main", Profile: frame.NativeGo}, Setup: func(_ context.Context, setup frame.Setup) ([]frame.ExportValue, error) {
		_, err := setup.Own(frame.Resource{Name: "plugin resource", Close: func(context.Context) (frame.ReleaseState, error) { return frame.ResourceReleased, original }})
		return nil, err
	}})
	_, err = activate(ctx, host, unitRoot(frame.UnitRef{InstallationID: "failure", Release: plugin.Revision(), UnitID: "main"}))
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
	plugin := installNative(t, host, "nested", frame.Unit{Declaration: frame.UnitDeclaration{ID: "main", Profile: frame.NativeGo}, Setup: func(context.Context, frame.Setup) ([]frame.ExportValue, error) { return nil, nil }})
	unit := frame.UnitRef{InstallationID: "nested", Release: plugin.Revision(), UnitID: "main"}
	owner := frame.NewLifetime(context.Background())
	t.Cleanup(func() {
		if outcome, err := owner.Close(testContext(t)); !outcome.Released {
			t.Errorf("owner close: %+v, %v", outcome, err)
		}
	})
	scope, err := host.Admission().OpenScope(ctx, "nested-consumer")
	testcheck.NoError(t, err)
	root, err := acquire(ctx, host, unitRoot(unit), framehost.UseConfig{Owner: owner, Scope: scope})
	testcheck.NoError(t, err)
	plan, err := host.Plan(ctx, framehost.PlanRequest{Realm: root.Realm(), UnitRoots: []frame.UnitRef{unit}})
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

func TestInterruptedPreparationSettlesItsOriginalInstance(t *testing.T) {
	original := errors.New("original preparation failure")
	for _, exit := range []struct {
		name      string
		interrupt func()
		want      error
	}{
		{"panic", func() { panic(original) }, original},
		{"goexit", runtime.Goexit, frame.ErrCallbackExited},
	} {
		for _, phase := range []string{"setup", "activation"} {
			t.Run(exit.name+" "+phase, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					host := testHost(t, framehost.Config{})
					cleanup := make(chan struct{}, 1)
					plugin := installNative(t, host, "worker", frame.Unit{
						Declaration: frame.UnitDeclaration{ID: "main", Profile: frame.NativeGo},
						Setup: func(_ context.Context, setup frame.Setup) ([]frame.ExportValue, error) {
							if _, err := setup.Cleanup("original resource", func() error {
								cleanup <- struct{}{}
								return nil
							}); err != nil {
								return nil, err
							}
							if phase == "setup" {
								exit.interrupt()
							}
							return nil, setup.OnActivate(func(context.Context) error {
								exit.interrupt()
								return nil
							})
						},
					})
					ctx, cancel := context.WithTimeout(t.Context(), time.Second)
					defer cancel()
					_, err := activate(ctx, host, unitRoot(frame.UnitRef{InstallationID: "worker", Release: plugin.Revision(), UnitID: "main"}))
					testcheck.ErrorIs(t, err, exit.want, "interrupted preparation lost its conclusion")
					testcheck.NoError(t, ctx.Err())
					testcheck.Await(t, ctx, cleanup, "the original instance did not release its resource")
				})
			})
		}
	}
}
