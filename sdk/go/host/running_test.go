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

func TestStartDoesNotReserveUseResources(t *testing.T) {
	for _, scenario := range []struct {
		name         string
		maxResources int
		occupiedUse  bool
	}{
		{name: "only the instance resource fits", maxResources: 1},
		{name: "use capacity is occupied", occupiedUse: true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			ctx := testContext(t)
			lifetime, err := frame.NewLifetimeWithLimits(t.Context(), frame.LifetimeLimits{MaxResources: scenario.maxResources})
			testcheck.NoError(t, err)
			host := testHost(t, framehost.Config{Lifetime: lifetime, Limits: framehost.Limits{MaxUses: 1}})
			owner, grant := ownerAndScope(t, host)
			if scenario.occupiedUse {
				plugin := installNative(t, host, "borrowed", framehost.Unit{
					Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo},
					Setup:       func(context.Context, framehost.Setup) ([]framehost.ExportValue, error) { return nil, nil },
				})
				root := framehost.UnitRef{InstallationID: "borrowed", Release: plugin.Revision(), UnitID: "main"}
				_, err := host.AcquireUnit(ctx, "", root, framehost.UseConfig{Owner: owner, Scope: grant})
				testcheck.NoError(t, err)
			}
			root, cleanups := installCleanupProbe(t, host, "worker", "worker")
			first, err := host.StartUnit(ctx, grant, root)
			if err != nil {
				t.Fatalf("start claim required an unrelated Use reservation: %v", err)
			}
			second, err := host.StartUnit(ctx, grant, root)
			testcheck.NoError(t, err)
			if first.ID() != second.ID() {
				t.Fatal("independent claims did not share the original instance")
			}
			if err := first.Stop(ctx); err != nil || cleanups.Load() != 0 {
				t.Fatalf("one claim retired another client's instance: cleanups=%d error=%v", cleanups.Load(), err)
			}
			if err := second.Stop(ctx); err != nil || cleanups.Load() != 1 {
				t.Fatalf("final claim did not retire the original instance once: cleanups=%d error=%v", cleanups.Load(), err)
			}
		})
	}
}

func TestStartRefusesGrantFencedDuringPreparation(t *testing.T) {
	ctx := testContext(t)
	host := testHost(t, framehost.Config{})
	grant, err := host.Admission().OpenScope(ctx, "worker")
	testcheck.NoError(t, err)
	var cleanups atomic.Int32
	plugin := installNative(t, host, "worker", framehost.Unit{
		Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo},
		Setup: func(_ context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
			if _, err := setup.Cleanup("worker", func() error { cleanups.Add(1); return nil }); err != nil {
				return nil, err
			}
			return nil, setup.OnActivate(func(context.Context) error {
				host.Admission().FenceScope(grant.ID())
				return nil
			})
		},
	})
	root := framehost.UnitRef{InstallationID: "worker", Release: plugin.Revision(), UnitID: "main"}
	if running, err := host.StartUnit(ctx, grant, root); running.Valid() || err == nil {
		t.Fatalf("preparation replaced the original fenced grant: running=%v error=%v", running, err)
	}
	testcheck.NoError(t, host.WaitRetired(ctx, "worker"))
	if cleanups.Load() != 1 {
		t.Fatalf("refused start did not retire its original preparation once: %d", cleanups.Load())
	}
}

func TestRunningStopJoinsOriginalRetirementAfterCanceledWait(t *testing.T) {
	host := testHost(t, framehost.Config{})
	entered, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	t.Cleanup(unblock)
	var cleanups atomic.Int32
	plugin := installNative(t, host, "worker", framehost.Unit{
		Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo},
		Setup: func(_ context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
			_, err := setup.Cleanup("worker", func() error {
				cleanups.Add(1)
				close(entered)
				<-release
				return nil
			})
			return nil, err
		},
	})
	grant, err := host.Admission().OpenScope(t.Context(), "worker-scope")
	testcheck.NoError(t, err)
	running, err := host.StartUnit(t.Context(), grant, framehost.UnitRef{InstallationID: "worker", Release: plugin.Revision(), UnitID: "main"})
	testcheck.NoError(t, err)
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	testcheck.ErrorIs(t, running.Stop(canceled), context.Canceled, "canceled stop wait")
	select {
	case <-entered:
	case <-t.Context().Done():
		t.Fatal(t.Context().Err())
	}
	testcheck.ErrorIs(t, running.Stop(canceled), context.Canceled, "cancellation replaced the original retirement")
	finished := make(chan error, 2)
	for range cap(finished) {
		go func() { finished <- running.Stop(t.Context()) }()
	}
	unblock()
	for range cap(finished) {
		testcheck.NoError(t, <-finished)
	}
	if err := running.Stop(canceled); err != nil || cleanups.Load() != 1 {
		t.Fatalf("completed retirement changed: cleanups=%d error=%v", cleanups.Load(), err)
	}
}

func TestEveryStartClaimJoinsAuthoritativeRetirement(t *testing.T) {
	for _, operation := range []struct {
		name   string
		retire func(context.Context, framehost.Host, framehost.RunningUnit, framehost.ScopeGrant) error
	}{
		{name: "instance", retire: func(ctx context.Context, host framehost.Host, running framehost.RunningUnit, _ framehost.ScopeGrant) error {
			return host.RetireInstance(ctx, running.ID())
		}},
		{name: "installation", retire: func(ctx context.Context, host framehost.Host, _ framehost.RunningUnit, _ framehost.ScopeGrant) error {
			return host.Retire(ctx, "worker")
		}},
		{name: "scope", retire: func(_ context.Context, host framehost.Host, _ framehost.RunningUnit, grant framehost.ScopeGrant) error {
			host.Admission().FenceScope(grant.ID())
			return nil
		}},
		{name: "host", retire: func(ctx context.Context, host framehost.Host, _ framehost.RunningUnit, _ framehost.ScopeGrant) error {
			wait, cancel := context.WithCancel(ctx)
			cancel()
			outcome, err := host.Close(wait)
			if outcome.Released {
				return errors.New("host supplied proof before original resource release")
			}
			if errors.Is(err, context.Canceled) || errors.Is(err, frame.ErrUnconfirmedRelease) {
				return nil
			}
			return err
		}},
	} {
		t.Run(operation.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				host := testHost(t, framehost.Config{})
				var original frame.ResourceHandle
				var cleanups atomic.Int32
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
				grant, err := host.Admission().OpenScope(t.Context(), "original-owner")
				testcheck.NoError(t, err)
				root := framehost.UnitRef{InstallationID: "worker", Release: plugin.Revision(), UnitID: "main"}
				first, err := host.StartUnit(t.Context(), grant, root)
				testcheck.NoError(t, err)
				second, err := host.StartUnit(t.Context(), grant, root)
				testcheck.NoError(t, err)
				host.Admission().RequireRecovery(errors.New("original recovery barrier"))
				testcheck.NoError(t, operation.retire(t.Context(), host, first, grant))
				synctest.Wait()
				canceled, cancel := context.WithCancel(t.Context())
				cancel()
				for _, claim := range []framehost.RunningUnit{first, second} {
					testcheck.ErrorIs(t, claim.Stop(canceled), context.Canceled, "claim did not join the original pending retirement")
				}
				testcheck.NoError(t, original.ConfirmReleased(nil))
				testcheck.NoError(t, host.WaitInstanceRetired(t.Context(), first.ID()))
				for _, claim := range []framehost.RunningUnit{first, second} {
					if err := claim.Stop(canceled); err != nil {
						t.Errorf("completed retirement lost its original proof: %v", err)
					}
				}
				if cleanups.Load() != 1 {
					t.Fatalf("claim observations repeated original cleanup: %d", cleanups.Load())
				}
			})
		})
	}
}

func TestStartClaimsShareOriginalInstanceWorkCapacity(t *testing.T) {
	host := testHost(t, framehost.Config{})
	var lifetime frame.Lifetime
	var preparations, cleanups atomic.Int32
	plugin := installNative(t, host, "worker", framehost.Unit{
		Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo},
		Setup: func(_ context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
			lifetime = setup.Lifetime()
			preparations.Add(1)
			_, err := setup.Cleanup("original execution", func() error { cleanups.Add(1); return nil })
			return nil, err
		},
	})
	grant, err := host.Admission().OpenScope(t.Context(), "original-capacity")
	testcheck.NoError(t, err)
	root := framehost.UnitRef{InstallationID: "worker", Release: plugin.Revision(), UnitID: "main"}
	first, err := host.StartUnit(t.Context(), grant, root)
	testcheck.NoError(t, err)
	defer first.Stop(t.Context())
	var holds []frame.Work
	defer func() {
		for _, hold := range holds {
			hold.Finish()
		}
	}()
	for {
		hold, err := lifetime.Hold()
		if err != nil {
			if !errors.Is(err, frame.ErrCapacity) {
				t.Fatal(err)
			}
			break
		}
		holds = append(holds, hold)
	}
	if extra, err := host.StartUnit(t.Context(), grant, root); extra.Valid() || !errors.Is(err, frame.ErrCapacity) {
		if extra.Valid() {
			_ = extra.Stop(t.Context())
		}
		t.Errorf("start claim escaped its original instance capacity: valid=%t error=%v", extra.Valid(), err)
	}
	for _, hold := range holds {
		hold.Finish()
	}
	second, err := host.StartUnit(t.Context(), grant, root)
	testcheck.NoError(t, err)
	if second.ID() != first.ID() || preparations.Load() != 1 {
		t.Fatal("capacity refusal replaced the original preparation")
	}
	if err := first.Stop(t.Context()); err != nil || cleanups.Load() != 0 {
		t.Fatalf("one claim released another's original execution: cleanups=%d error=%v", cleanups.Load(), err)
	}
	if err := second.Stop(t.Context()); err != nil || cleanups.Load() != 1 {
		t.Fatalf("final claim lost original exit: cleanups=%d error=%v", cleanups.Load(), err)
	}
}

func TestPendingStartClaimsRetainTheirOriginalPreparation(t *testing.T) {
	for _, cancelAll := range []bool{false, true} {
		name := "one waiter remains"
		if cancelAll {
			name = "all waiters cancel"
		}
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				host := testHost(t, framehost.Config{})
				entered, release := make(chan struct{}), make(chan struct{})
				var preparations, cleanups atomic.Int32
				plugin := installNative(t, host, "worker", framehost.Unit{
					Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo},
					Setup: func(ctx context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
						preparations.Add(1)
						if _, err := setup.Cleanup("original worker", func() error { cleanups.Add(1); return nil }); err != nil {
							return nil, err
						}
						close(entered)
						select {
						case <-release:
							return nil, nil
						case <-ctx.Done():
							return nil, frame.ContextError(ctx)
						}
					},
				})
				grant, err := host.Admission().OpenScope(t.Context(), "worker-owner")
				testcheck.NoError(t, err)
				root := framehost.UnitRef{InstallationID: "worker", Release: plugin.Revision(), UnitID: "main"}
				firstContext, cancelFirst := context.WithCancel(t.Context())
				defer cancelFirst()
				first := make(chan error, 1)
				go func() { _, err := host.StartUnit(firstContext, grant, root); first <- err }()
				<-entered
				secondContext, cancelSecond := context.WithCancel(t.Context())
				defer cancelSecond()
				type startResult struct {
					running framehost.RunningUnit
					err     error
				}
				second := make(chan startResult, 1)
				go func() {
					running, err := host.StartUnit(secondContext, grant, root)
					second <- startResult{running, err}
				}()
				synctest.Wait()
				cancelFirst()
				testcheck.ErrorIs(t, <-first, context.Canceled, "first wait did not cancel")
				synctest.Wait()
				if cleanups.Load() != 0 || preparations.Load() != 1 {
					t.Fatalf("one canceled claim changed another's preparation: preparations=%d, cleanups=%d", preparations.Load(), cleanups.Load())
				}
				if cancelAll {
					cancelSecond()
					result := <-second
					if result.running.Valid() || !errors.Is(result.err, context.Canceled) {
						t.Fatalf("second wait did not cancel: %+v", result)
					}
					synctest.Wait()
				} else {
					close(release)
					result := <-second
					if result.err != nil || !result.running.Valid() {
						t.Fatalf("original remaining claim did not start: %+v", result)
					}
					testcheck.NoError(t, result.running.Stop(t.Context()))
				}
				if cleanups.Load() != 1 || preparations.Load() != 1 {
					t.Errorf("original preparation did not retire once: preparations=%d, cleanups=%d", preparations.Load(), cleanups.Load())
				}
			})
		})
	}
}

func TestCanceledStartRetainsOriginalUnconfirmedExit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		host := testHost(t, framehost.Config{})
		request, cancel := context.WithCancel(t.Context())
		defer cancel()
		var preparations, cleanups atomic.Int32
		var original frame.ResourceHandle
		plugin := installNative(t, host, "worker", framehost.Unit{
			Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo},
			Setup: func(_ context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
				generation := preparations.Add(1)
				resource, err := setup.Own(frame.Resource{Name: "original execution", Close: func(context.Context) (frame.ReleaseState, error) {
					cleanups.Add(1)
					if generation == 1 {
						return frame.ResourceUnconfirmed, nil
					}
					return frame.ResourceReleased, nil
				}})
				if err != nil {
					return nil, err
				}
				if generation == 1 {
					original = resource
				}
				return nil, setup.OnActivate(func(context.Context) error { cancel(); return nil })
			},
		})
		grant, err := host.Admission().OpenScope(t.Context(), "worker-owner")
		testcheck.NoError(t, err)
		root := framehost.UnitRef{InstallationID: "worker", Release: plugin.Revision(), UnitID: "main"}
		if running, err := host.StartUnit(request, grant, root); running.Valid() || !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled start handed off its claim: valid=%v, error=%v", running.Valid(), err)
		}
		synctest.Wait()
		if cleanups.Load() != 1 {
			t.Fatalf("original preparation did not request exit: %d", cleanups.Load())
		}
		if running, err := host.StartUnit(t.Context(), grant, root); running.Valid() || !errors.Is(err, framehost.ErrInUse) {
			t.Fatalf("cancellation replaced an unconfirmed execution: valid=%v, error=%v", running.Valid(), err)
		}
		testcheck.NoError(t, original.ConfirmReleased(nil))
		synctest.Wait()
		next, err := host.StartUnit(t.Context(), grant, root)
		testcheck.NoError(t, err)
		if err := next.Stop(t.Context()); err != nil || cleanups.Load() != 2 || preparations.Load() != 2 {
			t.Errorf("late proof replaced or repeated original cleanup: preparations=%d, cleanups=%d, error=%v", preparations.Load(), cleanups.Load(), err)
		}
	})
}

func TestCanceledStartRetiresOnlyItsOriginalPreparation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		host := testHost(t, framehost.Config{})
		request, cancel := context.WithCancel(t.Context())
		defer cancel()
		var preparations, cleanups atomic.Int32
		plugin := installNative(t, host, "worker", framehost.Unit{
			Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo},
			Setup: func(_ context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
				preparations.Add(1)
				if _, err := setup.Cleanup("original worker", func() error { cleanups.Add(1); return nil }); err != nil {
					return nil, err
				}
				return nil, setup.OnActivate(func(context.Context) error { cancel(); return nil })
			},
		})
		grant, err := host.Admission().OpenScope(t.Context(), "worker-owner")
		testcheck.NoError(t, err)
		root := framehost.UnitRef{InstallationID: "worker", Release: plugin.Revision(), UnitID: "main"}
		if running, err := host.StartUnit(request, grant, root); running.Valid() || !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled request acquired a start claim: valid=%v, error=%v", running.Valid(), err)
		}
		synctest.Wait()
		if cleanups.Load() != 1 {
			t.Errorf("canceled start left its original preparation running: cleanups=%d, instances=%+v", cleanups.Load(), host.Observations())
		}
		if err := host.Admission().ValidateScope(grant); err != nil {
			t.Fatalf("canceled request fenced another owner's permission: %v", err)
		}
		next, err := host.StartUnit(t.Context(), grant, root)
		testcheck.NoError(t, err)
		if preparations.Load() != 2 {
			t.Errorf("fresh start adopted abandoned preparation: preparations=%d", preparations.Load())
		}
		if err := next.Stop(t.Context()); err != nil || cleanups.Load() != 2 {
			t.Errorf("fresh start did not own its original retirement: cleanups=%d, error=%v", cleanups.Load(), err)
		}
	})
}

func TestRunningUnitCopiesShareOneStartClaim(t *testing.T) {
	ctx := testContext(t)
	host := testHost(t, framehost.Config{})
	root, cleanups := installCleanupProbe(t, host, "worker", "worker")
	grant, err := host.Admission().OpenScope(ctx, "worker-owner")
	testcheck.NoError(t, err)
	first, err := host.StartUnit(ctx, grant, root)
	testcheck.NoError(t, err)
	second, err := host.StartUnit(ctx, grant, root)
	testcheck.NoError(t, err)
	copied := first
	stopped := make(chan error, 2)
	go func() { stopped <- first.Stop(ctx) }()
	go func() { stopped <- copied.Stop(ctx) }()
	for range cap(stopped) {
		testcheck.NoError(t, <-stopped)
	}
	if first.ID() != copied.ID() || first.ID() != second.ID() || cleanups.Load() != 0 {
		t.Fatalf("copies consumed an independent start claim: first=%s, copy=%s, second=%s, cleanups=%d", first.ID(), copied.ID(), second.ID(), cleanups.Load())
	}
	third, err := host.StartUnit(ctx, grant, root)
	if err != nil {
		t.Fatalf("copied stop withdrew the shared instance: %v", err)
	}
	if third.ID() != second.ID() {
		t.Fatal("copy stopping replaced the original instance")
	}
	testcheck.NoError(t, second.Stop(ctx))
	if cleanups.Load() != 0 {
		t.Fatal("an independent claim stopped the remaining client")
	}
	testcheck.NoError(t, third.Stop(ctx))
	stoppedCopy := copied
	if err := stoppedCopy.Stop(ctx); err != nil || cleanups.Load() != 1 {
		t.Fatalf("original retirement changed: cleanups=%d, error=%v", cleanups.Load(), err)
	}
}

func TestOriginalStartClaimsCannotWithdrawSuccessor(t *testing.T) {
	ctx := testContext(t)
	host := testHost(t, framehost.Config{})
	root, cleanups := installCleanupProbe(t, host, "worker", "worker")
	grant, err := host.Admission().OpenScope(ctx, "worker-owner")
	testcheck.NoError(t, err)
	original, err := host.StartUnit(ctx, grant, root)
	testcheck.NoError(t, err)
	other, err := host.StartUnit(ctx, grant, root)
	testcheck.NoError(t, err)
	testcheck.NoError(t, host.RetireInstance(ctx, original.ID()))
	testcheck.NoError(t, host.WaitInstanceRetired(ctx, original.ID()))
	successor, err := host.StartUnit(ctx, grant, root)
	testcheck.NoError(t, err)
	if successor.ID() == original.ID() || other.ID() != original.ID() || cleanups.Load() != 1 {
		t.Fatal("successor did not follow the original instance's confirmed exit")
	}
	for _, claim := range []framehost.RunningUnit{original, other} {
		testcheck.NoError(t, claim.Stop(ctx))
	}
	current, err := host.StartUnit(ctx, grant, root)
	testcheck.NoError(t, err)
	if current.ID() != successor.ID() || cleanups.Load() != 1 {
		t.Fatal("an original start claim withdrew its successor")
	}
	for _, claim := range []framehost.RunningUnit{current, successor} {
		testcheck.NoError(t, claim.Stop(ctx))
	}
	if cleanups.Load() != 2 {
		t.Fatalf("original and successor cleanup count = %d", cleanups.Load())
	}
}

func TestScopedRetirementKeepsOriginalCancellationCause(t *testing.T) {
	ctx := testContext(t)
	host := testHost(t, framehost.Config{})
	notified := make(chan error, 1)
	var cleanups atomic.Int32
	plugin := installNative(t, host, "original-cause", framehost.Unit{
		Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo},
		Setup: func(_ context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
			_, err := setup.Own(frame.Resource{
				Name:   "original execution",
				Cancel: func(cause error) { notified <- cause },
				Close: func(context.Context) (frame.ReleaseState, error) {
					cleanups.Add(1)
					return frame.ResourceReleased, nil
				},
			})
			return nil, err
		},
	})
	grant, err := host.Admission().OpenScope(ctx, "original-start")
	testcheck.NoError(t, err)
	running, err := host.StartUnit(ctx, grant, framehost.UnitRef{InstallationID: "original-cause", Release: plugin.Revision(), UnitID: "main"})
	testcheck.NoError(t, err)
	host.Admission().FenceScope(grant.ID())
	testcheck.NoError(t, host.WaitInstanceRetired(ctx, running.ID()))
	select {
	case cause := <-notified:
		testcheck.ErrorIs(t, cause, framehost.ErrFenced, "instance retirement replaced its original fence")
	default:
		t.Fatal("original resource received no cancellation")
	}
	if err := running.Stop(ctx); err != nil || cleanups.Load() != 1 {
		t.Fatalf("original retirement changed its physical exit: cleanups=%d error=%v", cleanups.Load(), err)
	}
}

func TestScopedStartDoesNotAdoptInstallationScopedInstance(t *testing.T) {
	ctx := testContext(t)
	host := testHost(t, framehost.Config{})
	prepared := make(chan framehost.ScopeGrant, 2)
	var cleanups atomic.Int32
	plugin := installNative(t, host, "worker", framehost.Unit{
		Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo},
		Setup: func(_ context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
			prepared <- setup.ScopeGrant()
			_, err := setup.Cleanup("worker", func() error { cleanups.Add(1); return nil })
			return nil, err
		},
	})
	root := framehost.UnitRef{InstallationID: "worker", Release: plugin.Revision(), UnitID: "main"}
	_, err := host.ActivateUnit(ctx, "", root)
	testcheck.NoError(t, err)
	original := <-prepared
	grant, err := host.Admission().OpenScope(ctx, "scoped-worker")
	testcheck.NoError(t, err)
	if running, err := host.StartUnit(ctx, grant, root); running.Valid() || !errors.Is(err, framehost.ErrFenced) {
		t.Fatalf("installation-scoped runtime was adopted by another grant: %+v, %v", running, err)
	}
	host.Admission().FenceScope(grant.ID())
	if cleanups.Load() != 0 || original == grant {
		t.Fatal("refused start changed the original installation authority")
	}
	if _, err := host.ActivateUnit(ctx, "", root); err != nil || len(prepared) != 0 {
		t.Fatalf("refused scoped start replaced the shared instance: %v", err)
	}
	testcheck.NoError(t, host.Retire(ctx, "worker"))
	testcheck.NoError(t, host.WaitRetired(ctx, "worker"))
	grant, err = host.Admission().OpenScope(ctx, "scoped-worker")
	testcheck.NoError(t, err)
	running, err := host.StartUnit(ctx, grant, root)
	testcheck.NoError(t, err)
	if actual := <-prepared; actual != grant {
		t.Fatalf("new scoped instance used another authority: got=%s, want=%s", actual.ID(), grant.ID())
	}
	host.Admission().FenceScope(grant.ID())
	if err := host.WaitInstanceRetired(ctx, running.ID()); err != nil {
		t.Fatalf("original grant did not retire its instance: %v", err)
	}
	if err := running.Stop(ctx); err != nil || cleanups.Load() != 2 {
		t.Fatalf("original scoped retirement changed: cleanups=%d, error=%v", cleanups.Load(), err)
	}
}

func TestScopedStartKeepsInstallationScopedProviderAlive(t *testing.T) {
	ctx := testContext(t)
	host := testHost(t, framehost.Config{})
	service, err := framehost.NewContract[string]("shared.text", "1")
	testcheck.NoError(t, err)
	testcheck.NoError(t, host.Register(service))
	var providerPrepares, providerCleanups atomic.Int32
	provider := installNative(t, host, "provider", framehost.Unit{
		Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo, Exports: []framehost.ExportDeclaration{{Name: "text", Contract: service.Ref()}}},
		Setup: func(_ context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
			providerPrepares.Add(1)
			if _, err := setup.Cleanup("provider", func() error { providerCleanups.Add(1); return nil }); err != nil {
				return nil, err
			}
			return []framehost.ExportValue{framehost.Export("text", service).Value("shared")}, nil
		},
	})
	providerRef := source("provider", provider, "main", "text", service.Ref())
	_, err = host.Activate(ctx, providerRef)
	testcheck.NoError(t, err)
	var running []framehost.RunningUnit
	var grants []framehost.ScopeGrant
	var roots []framehost.UnitRef
	for _, id := range []string{"consumer-one", "consumer-two"} {
		grant, err := host.Admission().OpenScope(ctx, framehost.ScopeID(id))
		testcheck.NoError(t, err)
		consumer := installNative(t, host, id, framehost.Unit{
			Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo, Imports: []framehost.ImportDeclaration{{Slot: "text", Contract: service.Ref(), Fixed: []framehost.ExportRef{providerRef}}}},
			Setup: func(_ context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
				if setup.ScopeGrant() != grant {
					return nil, errors.New("consumer prepared under another grant")
				}
				text, err := framehost.Required("text", service).Get(setup)
				if err != nil {
					return nil, err
				}
				if text != "shared" {
					return nil, errors.New("consumer received another provider")
				}
				return nil, nil
			},
		})
		root := framehost.UnitRef{InstallationID: framehost.InstallationID(id), Release: consumer.Revision(), UnitID: "main"}
		handle, err := host.StartUnit(ctx, grant, root)
		testcheck.NoError(t, err)
		running = append(running, handle)
		grants = append(grants, grant)
		roots = append(roots, root)
	}
	for i, grant := range grants {
		host.Admission().FenceScope(grant.ID())
		testcheck.NoError(t, host.WaitInstanceRetired(ctx, running[i].ID()))
		testcheck.NoError(t, running[i].Stop(ctx))
		for j := i + 1; j < len(running); j++ {
			additional, err := host.StartUnit(ctx, grants[j], roots[j])
			if err != nil {
				t.Fatalf("revocation stopped another consumer: %v", err)
			}
			if additional.ID() != running[j].ID() {
				t.Fatal("revocation replaced another consumer's instance")
			}
			testcheck.NoError(t, additional.Stop(ctx))
		}
		if _, err := host.Activate(ctx, providerRef); err != nil || providerPrepares.Load() != 1 || providerCleanups.Load() != 0 {
			t.Fatalf("consumer revocation changed its shared provider: prepares=%d, cleanups=%d, error=%v", providerPrepares.Load(), providerCleanups.Load(), err)
		}
	}
}

func TestScopedStartRefusesInstallationScopedPreparationBeforeWaiting(t *testing.T) {
	ctx := testContext(t)
	host := testHost(t, framehost.Config{})
	entered, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	t.Cleanup(unblock)
	plugin := installNative(t, host, "preparing", framehost.Unit{
		Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo},
		Setup: func(context.Context, framehost.Setup) ([]framehost.ExportValue, error) {
			close(entered)
			<-release
			return nil, nil
		},
	})
	root := framehost.UnitRef{InstallationID: "preparing", Release: plugin.Revision(), UnitID: "main"}
	activated := make(chan error, 1)
	go func() {
		_, err := host.ActivateUnit(ctx, "", root)
		activated <- err
	}()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	grant, err := host.Admission().OpenScope(ctx, "scoped-start")
	testcheck.NoError(t, err)
	if running, err := host.StartUnit(ctx, grant, root); running.Valid() || !errors.Is(err, framehost.ErrFenced) {
		t.Fatalf("scoped start waited for another authority's plugin preparation: %+v, %v", running, err)
	}
	unblock()
	if err := <-activated; err != nil {
		t.Fatalf("refused start disturbed installation activation: %v", err)
	}
}
