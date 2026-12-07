package host

import (
	"context"
	"errors"
	"runtime"
	"sync"
	"testing"
	"weak"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

type retainedHostPayload struct{ bytes [1 << 20]byte }

func awaitOwnerCollected[T any](t *testing.T, value weak.Pointer[T]) {
	t.Helper()
	for range 100 {
		runtime.GC()
		if value.Value() == nil {
			return
		}
		runtime.Gosched()
	}
	t.Fatal("terminal handle retained its former resource owner")
}

func closedLifetime(t *testing.T) (frame.Close, weak.Pointer[retainedHostPayload]) {
	t.Helper()
	value := new(retainedHostPayload)
	value.bytes[0] = 1
	type key struct{}
	owner := frame.NewLifetime(context.WithValue(context.Background(), key{}, value))
	exit := owner.BeginClose(frame.ErrClosed)
	if outcome, err := exit.WaitReleased(t.Context()); err != nil || !outcome.Released {
		t.Fatalf("close: %+v, %v", outcome, err)
	}
	return exit, weak.Make(value)
}

func TestTerminalExitDoesNotRetainOriginalContext(t *testing.T) {
	exit, value := closedLifetime(t)
	awaitOwnerCollected(t, value)
	if outcome, err := exit.Wait(t.Context()); err != nil || !outcome.Released {
		t.Fatalf("retained observation: %+v, %v", outcome, err)
	}
	runtime.KeepAlive(exit)
}

func closedUse(t *testing.T) (Use, weak.Pointer[hostState], weak.Pointer[retainedHostPayload]) {
	t.Helper()
	ctx := t.Context()
	host, err := New(ctx, Config{})
	testcheck.NoError(t, err)
	service, err := NewContract[*retainedHostPayload]("retention.value", "1")
	testcheck.NoError(t, err)
	testcheck.NoError(t, host.Register(service))
	value := new(retainedHostPayload)
	value.bytes[0] = 1
	plugin, err := Define(Definition{Revision: framevalue.Hash([]byte("retention")), Units: []Unit{{
		Declaration: UnitDeclaration{ID: "value", Profile: NativeGo, Exports: []ExportDeclaration{{Name: "value", Contract: service.Ref()}}},
		Setup: func(context.Context, Setup) ([]ExportValue, error) {
			return []ExportValue{Export("value", service).Value(value)}, nil
		},
	}}})
	testcheck.NoError(t, err)
	_, err = host.Install(ctx, InstallationConfig{ID: "retention", Plugin: plugin, Enabled: true})
	testcheck.NoError(t, err)
	source := ExportRef{InstallationID: "retention", Release: plugin.Revision(), UnitID: "value", Export: "value", Contract: service.Ref()}
	binding, err := host.Activate(ctx, source)
	testcheck.NoError(t, err)
	owner := frame.NewLifetime(ctx)
	scope, err := host.Admission().OpenScope(ctx, "retention")
	testcheck.NoError(t, err)
	use, err := host.Acquire(ctx, binding, UseConfig{Owner: owner, Scope: scope})
	testcheck.NoError(t, err)
	testcheck.NoError(t, BorrowExport(ctx, use, source, func(_ context.Context, actual *retainedHostPayload) error {
		if actual != value {
			t.Fatal("borrow did not preserve the original native object")
		}
		return nil
	}))
	copied := use
	if outcome, err := use.Close(ctx); err != nil || !outcome.Released {
		t.Fatalf("use close: %+v, %v", outcome, err)
	}
	_, err = owner.Close(ctx)
	testcheck.NoError(t, err)
	if outcome, err := host.Close(ctx); err != nil || !outcome.Released {
		t.Fatalf("host close: %+v, %v", outcome, err)
	}
	return copied, weak.Make(host.hostState), weak.Make(value)
}

func TestTerminalUseDoesNotRetainHostOrNativeObject(t *testing.T) {
	use, host, value := closedUse(t)
	awaitOwnerCollected(t, host)
	awaitOwnerCollected(t, value)
	if outcome, err := use.Close(t.Context()); err != nil || !outcome.Released {
		t.Fatalf("original exit: %+v, %v", outcome, err)
	}
	if use.ID() == "" || len(use.Binding().Roots) != 1 {
		t.Fatal("terminal use lost its immutable identity")
	}
	testcheck.ErrorIs(t, BorrowExport(t.Context(), use, use.Sources()[0], func(context.Context, *retainedHostPayload) error {
		t.Fatal("terminal use dispatched work")
		return nil
	}), frame.ErrClosed, "terminal borrow")
	runtime.KeepAlive(use)
}

func retiredRunningUnit(t *testing.T, stop bool) (RunningUnit, weak.Pointer[hostState], weak.Pointer[retainedHostPayload]) {
	t.Helper()
	host, err := New(context.Background(), Config{})
	testcheck.NoError(t, err)
	value := new(retainedHostPayload)
	value.bytes[0] = 1
	unit := Unit{Declaration: UnitDeclaration{ID: "worker", Profile: NativeGo},
		Setup: func(context.Context, Setup) ([]ExportValue, error) {
			if value.bytes[0] != 1 {
				return nil, errors.New("retained payload changed")
			}
			return nil, nil
		},
	}
	plugin, err := Define(Definition{Revision: framevalue.Hash([]byte("running retention")), Units: []Unit{unit}})
	testcheck.NoError(t, err)
	installed, err := host.Install(t.Context(), InstallationConfig{ID: "worker", Plugin: plugin, Enabled: true})
	testcheck.NoError(t, err)
	grant, err := host.Admission().OpenScope(t.Context(), "running-retention")
	testcheck.NoError(t, err)
	running, err := host.StartUnit(t.Context(), grant, installed.Unit("worker"))
	testcheck.NoError(t, err)
	if stop {
		testcheck.NoError(t, running.Stop(t.Context()))
	}
	if outcome, err := host.Close(t.Context()); err != nil || !outcome.Released {
		t.Fatalf("host close: %+v, %v", outcome, err)
	}
	testcheck.NoError(t, host.WaitInstanceRetired(t.Context(), running.ID()))
	return running, weak.Make(host.hostState), weak.Make(value)
}

func TestStoppedRunningUnitDoesNotRetainHostOrPlugin(t *testing.T) {
	running, host, value := retiredRunningUnit(t, true)
	id := running.ID()
	awaitOwnerCollected(t, host)
	awaitOwnerCollected(t, value)
	if err := running.Stop(t.Context()); err != nil {
		t.Fatalf("original retirement: %v", err)
	}
	if id == "" || running.ID() != id {
		t.Fatal("stopped handle lost its original instance identity")
	}
	runtime.KeepAlive(running)
}

func TestHostRetiredStartClaimDoesNotRetainHostOrPlugin(t *testing.T) {
	running, host, value := retiredRunningUnit(t, false)
	awaitOwnerCollected(t, host)
	awaitOwnerCollected(t, value)
	if err := running.Stop(t.Context()); err != nil {
		t.Fatalf("terminal claim lost its original retirement: %v", err)
	}
	if running.ID() == "" {
		t.Fatal("retired claim lost its original instance identity")
	}
	runtime.KeepAlive(running)
}

func TestAccessCopiesEndWithOriginalBorrow(t *testing.T) {
	ctx := t.Context()
	host, err := New(ctx, Config{})
	testcheck.NoError(t, err)
	point, err := NewPoint[string, string]("example.access-copy", "1")
	testcheck.NoError(t, err)
	testcheck.NoError(t, host.Register(point))
	plugin, err := Define(Definition{Revision: framevalue.Hash([]byte("access-copy")), Units: []Unit{{
		Declaration: UnitDeclaration{ID: "main", Profile: NativeGo, Exports: []ExportDeclaration{{Name: "original", Contract: point.Ref()}}},
		Setup: func(context.Context, Setup) ([]ExportValue, error) {
			return []ExportValue{Offer("original", point).Value("metadata", "implementation")}, nil
		},
	}}})
	testcheck.NoError(t, err)
	_, err = host.Install(ctx, InstallationConfig{ID: "provider", Plugin: plugin, Enabled: true})
	testcheck.NoError(t, err)
	_, err = host.ActivateUnit(ctx, "", UnitRef{InstallationID: "provider", Release: plugin.Revision(), UnitID: "main"})
	testcheck.NoError(t, err)
	snapshot, err := host.Snapshot(ctx, point.Ref())
	testcheck.NoError(t, err)
	candidates, err := Candidates(snapshot, point)
	testcheck.NoError(t, err)
	selection, err := Select(snapshot, point, "original", candidates...)
	testcheck.NoError(t, err)
	plan, err := Capture(snapshot, selection.Ref())
	testcheck.NoError(t, err)
	owner := frame.NewLifetime(ctx)
	grant, err := host.Admission().OpenScope(ctx, "consumer")
	testcheck.NoError(t, err)
	use, err := host.Acquire(ctx, plan, UseConfig{Owner: owner, Scope: grant})
	testcheck.NoError(t, err)
	var original Access
	var copied Access
	testcheck.NoError(t, withAccess(ctx, use, func(access Access) error {
		original = access
		copied = access
		member, err := selection.One(copied)
		if err != nil || member.Value != "implementation" {
			t.Fatalf("live copied access lost its original member: %+v, %v", member, err)
		}
		saved := use
		use = Use{}
		defer func() { use = saved }()
		member, err = selection.One(access)
		if err != nil || member.Value != "implementation" {
			t.Fatalf("overwriting the user handle changed an admitted access: %+v, %v", member, err)
		}
		return nil
	}))
	for _, access := range []Access{original, copied} {
		if member, err := selection.One(access); !errors.Is(err, frame.ErrClosed) {
			t.Errorf("ended borrow still exposed its member: %+v, %v", member, err)
		}
	}
	if err := host.ValidateUse(ctx, use); err != nil {
		t.Fatalf("ending one borrow closed the surrounding Use: %v", err)
	}
	_, err = owner.Close(ctx)
	testcheck.NoError(t, err)
	_, err = host.Close(ctx)
	testcheck.NoError(t, err)
}

type retirementProgressContext struct {
	context.Context
	advance func()
}

func (ctx retirementProgressContext) Done() <-chan struct{} {
	ctx.advance()
	return ctx.Context.Done()
}

func TestRetirementWaitReadsConclusionBeforeObserverCancellation(t *testing.T) {
	first, second := errors.New("first settlement failure"), errors.New("second settlement failure")
	for _, retryFails := range []bool{false, true} {
		name := "confirmed completion"
		if retryFails {
			name = "new failure"
		}
		t.Run(name, func(t *testing.T) {
			for range 128 {
				retirement := newUseRetirement(frame.NewLifetime(t.Context()))
				retirement.fail(first)
				observed, _ := retirement.requestRetry()
				parent, cancel := context.WithCancel(t.Context())
				cancel()
				ctx := retirementProgressContext{Context: parent, advance: sync.OnceFunc(func() {
					if retryFails {
						retirement.fail(second)
					} else {
						retirement.complete()
					}
				})}
				err := retirement.await(ctx, observed)
				if !retryFails && err != nil || retryFails && !errors.Is(err, second) {
					t.Fatalf("observer cancellation replaced the original conclusion: %v", err)
				}
			}
		})
	}
}
