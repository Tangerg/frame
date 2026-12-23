package host_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/Tangerg/frame/internal/testcheck"
	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/sdk/go"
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
				plugin := installNative(t, host, "borrowed", frame.Unit{
					Declaration: frame.UnitDeclaration{ID: "main", Profile: frame.NativeGo},
					Setup:       func(context.Context, frame.Setup) ([]frame.ExportValue, error) { return nil, nil },
				})
				root := frame.UnitRef{InstallationID: "borrowed", Release: plugin.Revision(), UnitID: "main"}
				_, err := acquire(ctx, host, unitRoot(root), framehost.UseConfig{Owner: owner, Scope: grant})
				testcheck.NoError(t, err)
			}
			root, cleanups := installCleanupProbe(t, host, "worker", "worker")
			first, err := start(ctx, host, grant, root)
			testcheck.ErrorIs(t, err, nil, "start claim required an unrelated Use reservation")
			second, err := start(ctx, host, grant, root)
			testcheck.NoError(t, err)
			testcheck.Equal(t, first.ID(), second.ID(), "independent claims did not share the original instance")
			if err := first.Stop(ctx); err != nil || cleanups.Load() != 0 {
				t.Fatalf("one claim retired another client's instance: cleanups=%d error=%v", cleanups.Load(), err)
			}
			if err := second.Stop(ctx); err != nil || cleanups.Load() != 1 {
				t.Fatalf("final claim did not retire the original instance once: cleanups=%d error=%v", cleanups.Load(), err)
			}
		})
	}
}

func TestStartNeedsAnUnpreparedPlanWithOneRootUnit(t *testing.T) {
	ctx := testContext(t)
	host := testHost(t, framehost.Config{})
	_, grant := ownerAndScope(t, host)
	first, _ := installCleanupProbe(t, host, "first", "first")
	second, _ := installCleanupProbe(t, host, "second", "second")
	for _, test := range []struct {
		name  string
		roots []frame.UnitRef
	}{{"no root", nil}, {"two roots", []frame.UnitRef{first, second}}} {
		plan, err := host.Plan(ctx, framehost.PlanRequest{UnitRoots: test.roots})
		testcheck.NoError(t, err)
		_, err = host.Start(ctx, grant, plan)
		testcheck.ErrorIs(t, err, frame.ErrInvalid, test.name)
	}
	testcheck.Equal(t, len(host.Observations()), 0, "a refused start prepared a unit")
	prepared, err := activate(ctx, host, unitRoot(first))
	testcheck.NoError(t, err)
	_, err = host.Start(ctx, grant, prepared)
	testcheck.ErrorIs(t, err, frame.ErrInvalid, "start of a prepared plan")
	_, err = host.Activate(ctx, prepared)
	testcheck.ErrorIs(t, err, frame.ErrInvalid, "activation of a prepared plan")
}

func TestStartRunsARealmBoundUnitInTheRealmOfItsPlan(t *testing.T) {
	ctx := testContext(t)
	contract, err := frame.NewContract[string]("start.realm", "1")
	testcheck.NoError(t, err)
	driver := realmValueDriver{contract: contract, bound: true}
	host := testHost(t, framehost.Config{Drivers: []framehost.Driver{driver}})
	testcheck.NoError(t, host.Register(contract))
	plugin := installNative(t, host, "worker", frame.Unit{Declaration: frame.UnitDeclaration{ID: "main", Profile: driver.Profile(), Exports: []frame.ExportDeclaration{{Name: "value", Contract: contract.Ref()}}}})
	root := source("worker", plugin, "main", "value", contract.Ref())
	_, grant := ownerAndScope(t, host)
	for _, realm := range []framehost.RealmID{"left", "right"} {
		plan, err := host.Plan(ctx, framehost.PlanRequest{Realm: realm, Roots: []frame.ExportRef{root}, UnitRoots: []frame.UnitRef{root.UnitRef}})
		testcheck.NoError(t, err)
		running, err := host.Start(ctx, grant, plan)
		testcheck.NoError(t, err)
		snapshot, err := host.Snapshot(ctx, realm, contract.Ref())
		testcheck.NoError(t, err)
		members, err := snapshot.Candidates(contract.Ref())
		if err != nil || len(members) != 1 || members[0].InstanceID() != running.ID() {
			t.Fatalf("%s: started %s, but its Realm publishes %+v (%v)", realm, running.ID(), members, err)
		}
	}
}

func TestStartRefusesGrantFencedDuringPreparation(t *testing.T) {
	ctx := testContext(t)
	host := testHost(t, framehost.Config{})
	grant, err := host.Admission().OpenScope(ctx, "worker")
	testcheck.NoError(t, err)
	var cleanups atomic.Int32
	plugin := installNative(t, host, "worker", frame.Unit{
		Declaration: frame.UnitDeclaration{ID: "main", Profile: frame.NativeGo},
		Setup: func(_ context.Context, setup frame.Setup) ([]frame.ExportValue, error) {
			if _, err := setup.Cleanup("worker", func() error { cleanups.Add(1); return nil }); err != nil {
				return nil, err
			}
			return nil, setup.OnActivate(func(context.Context) error {
				host.Admission().FenceScope(grant.ID())
				return nil
			})
		},
	})
	root := frame.UnitRef{InstallationID: "worker", Release: plugin.Revision(), UnitID: "main"}
	if running, err := start(ctx, host, grant, root); running.Valid() || !errors.Is(err, framehost.ErrFenced) {
		t.Fatalf("preparation replaced the original fenced grant: running=%v error=%v", running, err)
	}
	testcheck.NoError(t, host.WaitRetired(ctx, "worker"))
	testcheck.Equal(t, cleanups.Load(), 1, "refused start did not retire its original preparation once")
}

func TestRunningStopJoinsOriginalRetirementAfterCanceledWait(t *testing.T) {
	host := testHost(t, framehost.Config{})
	entered, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	t.Cleanup(unblock)
	var cleanups atomic.Int32
	plugin := installNative(t, host, "worker", frame.Unit{
		Declaration: frame.UnitDeclaration{ID: "main", Profile: frame.NativeGo},
		Setup: func(_ context.Context, setup frame.Setup) ([]frame.ExportValue, error) {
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
	running, err := start(t.Context(), host, grant, frame.UnitRef{InstallationID: "worker", Release: plugin.Revision(), UnitID: "main"})
	testcheck.NoError(t, err)
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	testcheck.ErrorIs(t, running.Stop(canceled), context.Canceled, "canceled stop wait")
	testcheck.Await(t, t.Context(), entered, "entered")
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
		cause  error
		retire func(context.Context, framehost.Host, framehost.RunningUnit, framehost.ScopeGrant) error
	}{
		{name: "instance", retire: func(ctx context.Context, host framehost.Host, running framehost.RunningUnit, _ framehost.ScopeGrant) error {
			return host.RetireInstance(ctx, running.ID())
		}},
		{name: "installation", retire: func(ctx context.Context, host framehost.Host, _ framehost.RunningUnit, _ framehost.ScopeGrant) error {
			return host.Retire(ctx, "worker")
		}},
		{name: "scope", cause: framehost.ErrFenced, retire: func(_ context.Context, host framehost.Host, _ framehost.RunningUnit, grant framehost.ScopeGrant) error {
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
				notified := make(chan error, 1)
				plugin := installNative(t, host, "worker", frame.Unit{
					Declaration: frame.UnitDeclaration{ID: "main", Profile: frame.NativeGo},
					Setup: func(_ context.Context, setup frame.Setup) ([]frame.ExportValue, error) {
						var err error
						original, err = setup.Own(frame.Resource{
							Name:   "original execution",
							Cancel: func(cause error) { notified <- cause },
							Close: func(context.Context) (frame.ReleaseState, error) {
								cleanups.Add(1)
								return frame.ResourceUnconfirmed, nil
							},
						})
						return nil, err
					},
				})
				grant, err := host.Admission().OpenScope(t.Context(), "original-owner")
				testcheck.NoError(t, err)
				root := frame.UnitRef{InstallationID: "worker", Release: plugin.Revision(), UnitID: "main"}
				first, err := start(t.Context(), host, grant, root)
				testcheck.NoError(t, err)
				second, err := start(t.Context(), host, grant, root)
				testcheck.NoError(t, err)
				host.Admission().RequireRecovery(errors.New("original recovery barrier"))
				var requests sync.WaitGroup
				for range 8 {
					requests.Go(func() { testcheck.Check(t, operation.retire(t.Context(), host, first, grant)) })
				}
				requests.Wait()
				synctest.Wait()
				if cause := <-notified; operation.cause != nil && !errors.Is(cause, operation.cause) {
					t.Errorf("retirement replaced its original cancellation cause: %v", cause)
				}
				canceled, cancel := context.WithCancel(t.Context())
				cancel()
				for _, claim := range []framehost.RunningUnit{first, second} {
					testcheck.ErrorIs(t, claim.Stop(canceled), context.Canceled, "claim did not join the original pending retirement")
				}
				testcheck.NoError(t, original.ConfirmReleased(nil))
				testcheck.NoError(t, host.WaitInstanceRetired(t.Context(), first.ID()))
				for _, claim := range []framehost.RunningUnit{first, second} {
					testcheck.ErrorIs(t, claim.Stop(canceled), nil, "completed retirement lost its original proof")
				}
				testcheck.Equal(t, cleanups.Load(), 1, "claim observations repeated original cleanup")
			})
		})
	}
}

func TestStartClaimsShareOriginalInstanceWorkCapacity(t *testing.T) {
	host := testHost(t, framehost.Config{})
	var lifetime frame.Lifetime
	var preparations, cleanups atomic.Int32
	plugin := installNative(t, host, "worker", frame.Unit{
		Declaration: frame.UnitDeclaration{ID: "main", Profile: frame.NativeGo},
		Setup: func(_ context.Context, setup frame.Setup) ([]frame.ExportValue, error) {
			lifetime = setup.Lifetime()
			preparations.Add(1)
			_, err := setup.Cleanup("original execution", func() error { cleanups.Add(1); return nil })
			return nil, err
		},
	})
	grant, err := host.Admission().OpenScope(t.Context(), "original-capacity")
	testcheck.NoError(t, err)
	root := frame.UnitRef{InstallationID: "worker", Release: plugin.Revision(), UnitID: "main"}
	first, err := start(t.Context(), host, grant, root)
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
	if extra, err := start(t.Context(), host, grant, root); extra.Valid() || !errors.Is(err, frame.ErrCapacity) {
		if extra.Valid() {
			_ = extra.Stop(t.Context())
		}
		t.Errorf("start claim escaped its original instance capacity: valid=%t error=%v", extra.Valid(), err)
	}
	for _, hold := range holds {
		hold.Finish()
	}
	second, err := start(t.Context(), host, grant, root)
	testcheck.NoError(t, err)
	if second.ID() != first.ID() || preparations.Load() != 1 {
		t.Fatal("capacity refusal replaced the original preparation")
	}
	stopped := make(chan error, 2)
	for range cap(stopped) {
		go func() { stopped <- first.Stop(t.Context()) }()
	}
	for range cap(stopped) {
		testcheck.NoError(t, <-stopped)
	}
	testcheck.Equal(t, cleanups.Load(), 0, "one claim stopped twice released another's original execution")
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
				plugin := installNative(t, host, "worker", frame.Unit{
					Declaration: frame.UnitDeclaration{ID: "main", Profile: frame.NativeGo},
					Setup: func(ctx context.Context, setup frame.Setup) ([]frame.ExportValue, error) {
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
				root := frame.UnitRef{InstallationID: "worker", Release: plugin.Revision(), UnitID: "main"}
				firstContext, cancelFirst := context.WithCancel(t.Context())
				defer cancelFirst()
				first := make(chan error, 1)
				go func() { _, err := start(firstContext, host, grant, root); first <- err }()
				<-entered
				secondContext, cancelSecond := context.WithCancel(t.Context())
				defer cancelSecond()
				type startResult struct {
					running framehost.RunningUnit
					err     error
				}
				second := make(chan startResult, 1)
				go func() {
					running, err := start(secondContext, host, grant, root)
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
		plugin := installNative(t, host, "worker", frame.Unit{
			Declaration: frame.UnitDeclaration{ID: "main", Profile: frame.NativeGo},
			Setup: func(_ context.Context, setup frame.Setup) ([]frame.ExportValue, error) {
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
		root := frame.UnitRef{InstallationID: "worker", Release: plugin.Revision(), UnitID: "main"}
		if running, err := start(request, host, grant, root); running.Valid() || !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled start handed off its claim: valid=%v, error=%v", running.Valid(), err)
		}
		synctest.Wait()
		testcheck.Equal(t, cleanups.Load(), 1, "original preparation did not request exit")
		testcheck.ErrorIs(t, host.Admission().ValidateScope(grant), nil, "canceled request fenced another owner's permission")
		if running, err := start(t.Context(), host, grant, root); running.Valid() || !errors.Is(err, framehost.ErrInUse) {
			t.Fatalf("cancellation replaced an unconfirmed execution: valid=%v, error=%v", running.Valid(), err)
		}
		testcheck.NoError(t, original.ConfirmReleased(nil))
		synctest.Wait()
		next, err := start(t.Context(), host, grant, root)
		testcheck.NoError(t, err)
		if err := next.Stop(t.Context()); err != nil || cleanups.Load() != 2 || preparations.Load() != 2 {
			t.Errorf("late proof replaced or repeated original cleanup: preparations=%d, cleanups=%d, error=%v", preparations.Load(), cleanups.Load(), err)
		}
	})
}

func TestOriginalStartClaimsCannotWithdrawSuccessor(t *testing.T) {
	ctx := testContext(t)
	host := testHost(t, framehost.Config{})
	root, cleanups := installCleanupProbe(t, host, "worker", "worker")
	grant, err := host.Admission().OpenScope(ctx, "worker-owner")
	testcheck.NoError(t, err)
	original, err := start(ctx, host, grant, root)
	testcheck.NoError(t, err)
	other, err := start(ctx, host, grant, root)
	testcheck.NoError(t, err)
	testcheck.NoError(t, host.RetireInstance(ctx, original.ID()))
	testcheck.NoError(t, host.WaitInstanceRetired(ctx, original.ID()))
	successor, err := start(ctx, host, grant, root)
	testcheck.NoError(t, err)
	if successor.ID() == original.ID() || other.ID() != original.ID() || cleanups.Load() != 1 {
		t.Fatal("successor did not follow the original instance's confirmed exit")
	}
	for _, claim := range []framehost.RunningUnit{original, other} {
		testcheck.NoError(t, claim.Stop(ctx))
	}
	current, err := start(ctx, host, grant, root)
	testcheck.NoError(t, err)
	if current.ID() != successor.ID() || cleanups.Load() != 1 {
		t.Fatal("an original start claim withdrew its successor")
	}
	for _, claim := range []framehost.RunningUnit{current, successor} {
		testcheck.NoError(t, claim.Stop(ctx))
	}
	testcheck.Equal(t, cleanups.Load(), 2, "original and successor cleanup count")
}

func TestScopedStartDoesNotAdoptInstallationScopedInstance(t *testing.T) {
	ctx := testContext(t)
	host := testHost(t, framehost.Config{})
	prepared := make(chan framehost.ScopeGrant, 2)
	var cleanups atomic.Int32
	plugin := installNative(t, host, "worker", frame.Unit{
		Declaration: frame.UnitDeclaration{ID: "main", Profile: frame.NativeGo},
		Setup: func(_ context.Context, setup frame.Setup) ([]frame.ExportValue, error) {
			prepared <- setup.(framehost.Setup).ScopeGrant()
			_, err := setup.Cleanup("worker", func() error { cleanups.Add(1); return nil })
			return nil, err
		},
	})
	root := frame.UnitRef{InstallationID: "worker", Release: plugin.Revision(), UnitID: "main"}
	_, err := activate(ctx, host, unitRoot(root))
	testcheck.NoError(t, err)
	original := <-prepared
	grant, err := host.Admission().OpenScope(ctx, "scoped-worker")
	testcheck.NoError(t, err)
	if running, err := start(ctx, host, grant, root); running.Valid() || !errors.Is(err, framehost.ErrFenced) {
		t.Fatalf("installation-scoped runtime was adopted by another grant: %+v, %v", running, err)
	}
	host.Admission().FenceScope(grant.ID())
	if cleanups.Load() != 0 || original == grant {
		t.Fatal("refused start changed the original installation authority")
	}
	if _, err := activate(ctx, host, unitRoot(root)); err != nil || len(prepared) != 0 {
		t.Fatalf("refused scoped start replaced the shared instance: %v", err)
	}
	testcheck.NoError(t, host.Retire(ctx, "worker"))
	testcheck.NoError(t, host.WaitRetired(ctx, "worker"))
	grant, err = host.Admission().OpenScope(ctx, "scoped-worker")
	testcheck.NoError(t, err)
	running, err := start(ctx, host, grant, root)
	testcheck.NoError(t, err)
	if actual := <-prepared; actual != grant {
		t.Fatalf("new scoped instance used another authority: got=%s, want=%s", actual.ID(), grant.ID())
	}
	host.Admission().FenceScope(grant.ID())
	testcheck.ErrorIs(t, host.WaitInstanceRetired(ctx, running.ID()), nil, "original grant did not retire its instance")
	if err := running.Stop(ctx); err != nil || cleanups.Load() != 2 {
		t.Fatalf("original scoped retirement changed: cleanups=%d, error=%v", cleanups.Load(), err)
	}
}

func TestScopedStartKeepsInstallationScopedProviderAlive(t *testing.T) {
	ctx := testContext(t)
	host := testHost(t, framehost.Config{})
	service, err := frame.NewContract[string]("shared.text", "1")
	testcheck.NoError(t, err)
	testcheck.NoError(t, host.Register(service))
	var providerPrepares, providerCleanups atomic.Int32
	provider := installNative(t, host, "provider", frame.Unit{
		Declaration: frame.UnitDeclaration{ID: "main", Profile: frame.NativeGo, Exports: []frame.ExportDeclaration{{Name: "text", Contract: service.Ref()}}},
		Setup: func(_ context.Context, setup frame.Setup) ([]frame.ExportValue, error) {
			providerPrepares.Add(1)
			if _, err := setup.Cleanup("provider", func() error { providerCleanups.Add(1); return nil }); err != nil {
				return nil, err
			}
			return []frame.ExportValue{frame.Export("text", service).Value("shared")}, nil
		},
	})
	// The first start prepares the provider, and its grant is the first to end.
	providerRef := source("provider", provider, "main", "text", service.Ref())
	var running []framehost.RunningUnit
	var grants []framehost.ScopeGrant
	var roots []frame.UnitRef
	for _, id := range []string{"consumer-one", "consumer-two"} {
		grant, err := host.Admission().OpenScope(ctx, framehost.ScopeID(id))
		testcheck.NoError(t, err)
		consumer := installNative(t, host, id, frame.Unit{
			Declaration: frame.UnitDeclaration{ID: "main", Profile: frame.NativeGo, Imports: []frame.ImportDeclaration{{Slot: "text", Contract: service.Ref(), Fixed: []frame.ExportRef{providerRef}}}},
			Setup: func(_ context.Context, setup frame.Setup) ([]frame.ExportValue, error) {
				if setup.(framehost.Setup).ScopeGrant() != grant {
					return nil, errors.New("consumer prepared under another grant")
				}
				text, err := frame.Required("text", service).Get(setup)
				if err != nil {
					return nil, err
				}
				if text != "shared" {
					return nil, errors.New("consumer received another provider")
				}
				return nil, nil
			},
		})
		root := frame.UnitRef{InstallationID: frame.InstallationID(id), Release: consumer.Revision(), UnitID: "main"}
		handle, err := start(ctx, host, grant, root)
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
			additional, err := start(ctx, host, grants[j], roots[j])
			testcheck.ErrorIs(t, err, nil, "revocation stopped another consumer")
			testcheck.Equal(t, additional.ID(), running[j].ID(), "revocation replaced another consumer's instance")
			testcheck.NoError(t, additional.Stop(ctx))
		}
		if _, err := activate(ctx, host, exportRoots(providerRef)); err != nil || providerPrepares.Load() != 1 || providerCleanups.Load() != 0 {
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
	plugin := installNative(t, host, "preparing", frame.Unit{
		Declaration: frame.UnitDeclaration{ID: "main", Profile: frame.NativeGo},
		Setup: func(context.Context, frame.Setup) ([]frame.ExportValue, error) {
			close(entered)
			<-release
			return nil, nil
		},
	})
	root := frame.UnitRef{InstallationID: "preparing", Release: plugin.Revision(), UnitID: "main"}
	activated := make(chan error, 1)
	go func() {
		_, err := activate(ctx, host, unitRoot(root))
		activated <- err
	}()
	testcheck.Await(t, ctx, entered, "entered")
	grant, err := host.Admission().OpenScope(ctx, "scoped-start")
	testcheck.NoError(t, err)
	if running, err := start(ctx, host, grant, root); running.Valid() || !errors.Is(err, framehost.ErrFenced) {
		t.Fatalf("scoped start waited for another authority's plugin preparation: %+v, %v", running, err)
	}
	unblock()
	testcheck.ErrorIs(t, <-activated, nil, "refused start disturbed installation activation")
}
