package host_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/Tangerg/frame/internal/testcheck"
	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/sdk/go"
)

func TestUseRetirementEndsItsAdmissionAndChildren(t *testing.T) {
	ctx := testContext(t)
	host := testHost(t, framehost.Config{})
	plugin := installNative(t, host, "use-handle", frame.Unit{
		Declaration: frame.UnitDeclaration{ID: "main", Profile: frame.NativeGo},
		Setup: func(context.Context, frame.Setup) ([]frame.ExportValue, error) {
			return nil, nil
		},
	})
	owner, scope := ownerAndScope(t, host)
	root := frame.UnitRef{InstallationID: "use-handle", Release: plugin.Revision(), UnitID: "main"}
	plan, err := host.Plan(ctx, unitRoot(root))
	testcheck.NoError(t, err)
	use, err := host.Acquire(ctx, plan, framehost.UseConfig{Owner: owner, Scope: scope})
	testcheck.NoError(t, err)
	var zero framehost.Use
	testcheck.ErrorIs(t, host.ValidateUse(ctx, zero), frame.ErrInvalid, "zero handle retained admission")
	_, err = zero.Close(ctx)
	testcheck.ErrorIs(t, err, frame.ErrInvalid, "zero handle closed an owner")
	child, err := host.AcquireChild(ctx, use, plan)
	testcheck.NoError(t, err)
	if outcome, err := use.Close(ctx); err != nil || !outcome.Released {
		t.Fatalf("original retirement: %+v, %v", outcome, err)
	}
	if outcome, err := child.WaitRetired(ctx); err != nil || !outcome.Released {
		t.Fatalf("child outlived its original parent: %+v, %v", outcome, err)
	}
	testcheck.ErrorIs(t, host.ValidateUse(ctx, use), frame.ErrClosed, "retired Use retained admission")
	if use.ID() == "" || !use.Lifetime().Valid() {
		t.Fatal("retired Use lost its immutable identity")
	}
}

func TestChildAdmissionCapturesOriginalParentBeforePreparation(t *testing.T) {
	ctx := testContext(t)
	host := testHost(t, framehost.Config{})
	var parent framehost.Use
	plugin := installNative(t, host, "use-parent", frame.Unit{
		Declaration: frame.UnitDeclaration{ID: "parent", Profile: frame.NativeGo},
		Setup: func(context.Context, frame.Setup) ([]frame.ExportValue, error) {
			return nil, nil
		},
	}, frame.Unit{
		Declaration: frame.UnitDeclaration{ID: "child", Profile: frame.NativeGo},
		Setup: func(context.Context, frame.Setup) ([]frame.ExportValue, error) {
			parent = framehost.Use{}
			return nil, nil
		},
	})
	owner, scope := ownerAndScope(t, host)
	root := frame.UnitRef{InstallationID: "use-parent", Release: plugin.Revision(), UnitID: "parent"}
	var err error
	parent, err = acquire(ctx, host, unitRoot(root), framehost.UseConfig{Owner: owner, Scope: scope})
	testcheck.NoError(t, err)
	original := parent
	root.UnitID = "child"
	plan, err := host.Plan(ctx, unitRoot(root))
	testcheck.NoError(t, err)
	child, err := host.AcquireChild(ctx, parent, plan)
	testcheck.ErrorIs(t, err, nil, "preparation replaced the admitted parent")
	testcheck.Equal(t, parent.ID(), "", "preparation did not replace the caller's handle")
	testcheck.ErrorIs(t, host.ValidateUse(ctx, original), nil, "preparation replaced the original parent owner")
	if outcome, err := original.Close(ctx); err != nil || !outcome.Released {
		t.Fatalf("parent close: %+v, %v", outcome, err)
	}
	if outcome, err := child.WaitRetired(ctx); err != nil || !outcome.Released {
		t.Fatalf("child retirement: %+v, %v", outcome, err)
	}
}

func TestWithUseRetainsEarlyRetirementFailures(t *testing.T) {
	for _, returnCloseError := range []bool{false, true} {
		name := "scope owns cleanup failure"
		if returnCloseError {
			name = "callback returns same failure"
		}
		t.Run(name, func(t *testing.T) {
			host, err := framehost.New(t.Context(), framehost.Config{})
			testcheck.NoError(t, err)
			t.Cleanup(func() {
				if outcome, err := host.Close(testContext(t)); !outcome.Released || err != nil && !errors.Is(err, frame.ErrCloseFailed) {
					t.Errorf("Host did not retire original resources: outcome=%+v error=%v", outcome, err)
				}
			})
			plugin := installNative(t, host, "worker", frame.Unit{Declaration: frame.UnitDeclaration{ID: "main", Profile: frame.NativeGo}, Setup: func(context.Context, frame.Setup) ([]frame.ExportValue, error) { return nil, nil }})
			plan, err := host.Plan(t.Context(), unitRoot(frame.UnitRef{InstallationID: "worker", Release: plugin.Revision(), UnitID: "main"}))
			testcheck.NoError(t, err)
			grant, err := host.Admission().OpenScope(t.Context(), "scope-owner")
			testcheck.NoError(t, err)
			original := errors.New("original scoped cleanup failure")
			err = host.WithUse(t.Context(), grant, plan, func(use framehost.Use) error {
				if _, err := use.Lifetime().Own(frame.Resource{Name: "original scoped resource", Close: func(context.Context) (frame.ReleaseState, error) { return frame.ResourceReleased, original }}); err != nil {
					return err
				}
				_, closeErr := use.Close(t.Context())
				if returnCloseError {
					return closeErr
				}
				return nil
			})
			if !errors.Is(err, original) || !errors.Is(err, frame.ErrCloseFailed) || strings.Count(err.Error(), original.Error()) != 1 {
				t.Fatalf("scoped ownership lost or duplicated an early retirement failure: %v", err)
			}
		})
	}
}

type recordedUseRelease struct {
	approval framehost.UseApproval
	proof    frame.ReleaseProof
}

type useRetirementProtection struct {
	approve      func() (framehost.CommitState, error)
	approval     framehost.UseApproval
	releases     chan recordedUseRelease
	releaseCalls atomic.Int64
}

func (p *useRetirementProtection) ApproveUse(_ context.Context, approval framehost.UseApproval) (framehost.CommitState, error) {
	p.approval = approval
	return p.approve()
}

func (p *useRetirementProtection) SettleUse(_ context.Context, approval framehost.UseApproval, proof frame.ReleaseProof) error {
	p.releaseCalls.Add(1)
	p.releases <- recordedUseRelease{approval: approval, proof: proof}
	return nil
}

func TestUseRetiresWhenItsOriginalLifetimeCloses(t *testing.T) {
	for _, test := range []struct {
		name  string
		close func(context.Context, framehost.Use) (frame.CloseOutcome, error)
	}{
		{"use close", func(ctx context.Context, use framehost.Use) (frame.CloseOutcome, error) {
			return use.Close(ctx)
		}},
		{"lifetime close", func(ctx context.Context, use framehost.Use) (frame.CloseOutcome, error) {
			return use.Lifetime().Close(ctx)
		}},
		{"lifetime begin close", func(ctx context.Context, use framehost.Use) (frame.CloseOutcome, error) {
			return use.Lifetime().BeginClose(frame.ErrClosed).Wait(ctx)
		}},
	} {
		for _, lateProof := range []bool{false, true} {
			name := "cleanup proof"
			if lateProof {
				name = "late proof"
			}
			t.Run(test.name+"/"+name, func(t *testing.T) {
				ctx := testContext(t)
				host := testHost(t, framehost.Config{Limits: framehost.Limits{MaxUses: 1}})
				plugin := installNative(t, host, "provider", frame.Unit{
					Declaration: frame.UnitDeclaration{ID: "main", Profile: frame.NativeGo},
					Setup:       func(context.Context, frame.Setup) ([]frame.ExportValue, error) { return nil, nil },
				})
				plan, err := host.Plan(ctx, unitRoot(frame.UnitRef{InstallationID: "provider", Release: plugin.Revision(), UnitID: "main"}))
				testcheck.NoError(t, err)
				owner, scope := ownerAndScope(t, host)
				config := framehost.UseConfig{Owner: owner, Scope: scope}
				use, err := host.Acquire(ctx, plan, config)
				testcheck.NoError(t, err)
				var closes atomic.Int64
				resource, err := use.Lifetime().Own(frame.Resource{Name: "original resource", Close: func(context.Context) (frame.ReleaseState, error) {
					closes.Add(1)
					if lateProof {
						return frame.ResourceUnconfirmed, nil
					}
					return frame.ResourceReleased, nil
				}})
				testcheck.NoError(t, err)
				first, err := test.close(ctx, use)
				if lateProof {
					if first.Released || !errors.Is(err, frame.ErrUnconfirmedRelease) {
						t.Fatalf("unconfirmed resource released its Use: %+v, %v", first, err)
					}
					_, err := host.Acquire(ctx, plan, config)
					testcheck.ErrorIs(t, err, frame.ErrCapacity, "unconfirmed Use released capacity")
					testcheck.NoError(t, resource.ConfirmReleased(nil))
				} else if !first.Released || err != nil {
					t.Fatalf("resource close: %+v, %v", first, err)
				}
				retired, err := use.WaitRetired(ctx)
				if err != nil || !retired.Released || retired.ID != first.ID || closes.Load() != 1 {
					t.Fatalf("original close did not retire its Use once: %+v, %v, cleanups=%d", retired, err, closes.Load())
				}
				next, err := host.Acquire(ctx, plan, config)
				testcheck.ErrorIs(t, err, nil, "retired Use retained Host capacity")
				_, err = next.Close(ctx)
				testcheck.NoError(t, err)
			})
		}
	}
}

func TestConfirmedUseRetirementWinsCanceledWait(t *testing.T) {
	ctx := testContext(t)
	host := testHost(t, framehost.Config{})
	plugin := installNative(t, host, "retired", frame.Unit{
		Declaration: frame.UnitDeclaration{ID: "main", Profile: frame.NativeGo},
		Setup:       func(context.Context, frame.Setup) ([]frame.ExportValue, error) { return nil, nil },
	})
	owner, scope := ownerAndScope(t, host)
	use, err := acquire(ctx, host, unitRoot(frame.UnitRef{InstallationID: "retired", Release: plugin.Revision(), UnitID: "main"}), framehost.UseConfig{Owner: owner, Scope: scope})
	testcheck.NoError(t, err)
	original, err := use.Close(ctx)
	if err != nil || !original.Released {
		t.Fatalf("original Use did not retire: %+v, %v", original, err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	for range 128 {
		outcome, err := use.WaitRetired(canceled)
		if err != nil || !outcome.Released || outcome.ID != original.ID {
			t.Fatalf("cancelled observation replaced original completion: %+v, %v", outcome, err)
		}
	}
}

func TestUseOwnerCancellationSettlesOnceAcrossAdmission(t *testing.T) {
	for _, duringAdmission := range []bool{false, true} {
		name := "published use"
		if duringAdmission {
			name = "refused publication"
		}
		t.Run(name, func(t *testing.T) {
			ctx := testContext(t)
			parent, cancel := context.WithCancel(context.Background())
			defer cancel()
			owner := frame.NewLifetime(parent)
			protection := &useRetirementProtection{releases: make(chan recordedUseRelease, 1)}
			protection.approve = func() (framehost.CommitState, error) {
				if !duringAdmission {
					return framehost.Committed, nil
				}
				cancel()
				select {
				case <-owner.Context().Done():
					return framehost.Committed, nil
				case <-ctx.Done():
					return framehost.CommitIndeterminate, ctx.Err()
				}
			}
			host := testHost(t, framehost.Config{Authority: protectionAuthority(protection)})
			t.Cleanup(func() {
				if outcome, err := owner.Close(testContext(t)); err != nil || !outcome.Released {
					t.Errorf("owner close: %+v, %v", outcome, err)
				}
			})
			var providerCloses atomic.Int64
			plugin := installNative(t, host, "provider", frame.Unit{
				Declaration: frame.UnitDeclaration{ID: "main", Profile: frame.NativeGo},
				Setup: func(_ context.Context, setup frame.Setup) ([]frame.ExportValue, error) {
					_, err := setup.Own(frame.Resource{Name: "provider resource", Close: func(context.Context) (frame.ReleaseState, error) {
						providerCloses.Add(1)
						return frame.ResourceReleased, nil
					}})
					return nil, err
				},
			})
			scope, err := host.Admission().OpenScope(ctx, "test-caller")
			testcheck.NoError(t, err)
			unit := frame.UnitRef{InstallationID: "provider", Release: plugin.Revision(), UnitID: "main"}
			use, err := acquire(ctx, host, framehost.PlanRequest{Realm: "test-realm", UnitRoots: []frame.UnitRef{unit}}, framehost.UseConfig{Owner: owner, Scope: scope, ExecutionID: "test-execution"})
			var outcome frame.CloseOutcome
			if duringAdmission {
				if use.Valid() || !errors.Is(err, frame.ErrClosed) {
					t.Fatalf("closed owner accepted publication: %v, %v", use, err)
				}
			} else {
				testcheck.NoError(t, err)
				cancel()
				select {
				case <-use.Context().Done():
				case <-ctx.Done():
					t.Fatal("owner cancellation did not close its Use")
				}
				outcome, err = use.WaitRetired(ctx)
				if err != nil || !outcome.Released {
					t.Fatalf("cancelled owner retained its Use: %+v, %v", outcome, err)
				}
			}
			release := testcheck.Await(t, ctx, protection.releases, "original approved Use was never released")
			if release.approval.ID != protection.approval.ID || release.proof.CloseID == 0 || !duringAdmission && release.proof.CloseID != outcome.ID {
				t.Fatalf("settled another approval or close: %+v", release)
			}
			if outcome, err := host.Close(ctx); err != nil || !outcome.Released {
				t.Fatalf("retirement retained provider holds: %+v, %v", outcome, err)
			}
			if protection.releaseCalls.Load() != 1 || providerCloses.Load() != 1 {
				t.Fatalf("retirement repeated: settlements=%d, provider cleanups=%d", protection.releaseCalls.Load(), providerCloses.Load())
			}
		})
	}
}

func TestUseFollowsInstallationScopeForPreactivatedInstance(t *testing.T) {
	for _, scenario := range []struct {
		name     string
		captured bool
		draining bool
	}{
		{name: "declaration plan"},
		{name: "captured plan", captured: true},
		{name: "draining declaration plan", draining: true},
		{name: "draining captured plan", captured: true, draining: true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx := testContext(t)
				host := testHost(t, framehost.Config{})
				point, err := frame.NewPoint[string, string]("scope.original", "1")
				testcheck.NoError(t, err)
				testcheck.NoError(t, host.Register(point))
				var grant framehost.ScopeGrant
				var instanceID string
				var cleanups atomic.Int32
				plugin := installNative(t, host, "provider", frame.Unit{
					Declaration: frame.UnitDeclaration{ID: "main", Profile: frame.NativeGo, Exports: []frame.ExportDeclaration{{Name: "value", Contract: point.Ref()}}},
					Setup: func(_ context.Context, setup frame.Setup) ([]frame.ExportValue, error) {
						grant, instanceID = setup.(framehost.Setup).ScopeGrant(), setup.InstanceID()
						_, err := setup.Cleanup("original provider", func() error { cleanups.Add(1); return nil })
						return []frame.ExportValue{frame.Offer("value", point).Value("metadata", "original")}, err
					},
				})
				root := source("provider", plugin, "main", "value", point.Ref())
				_, err = activate(ctx, host, exportRoots(root))
				testcheck.NoError(t, err)
				plan, err := host.Plan(ctx, exportRoots(root))
				if scenario.captured {
					snapshot, snapshotErr := host.Snapshot(ctx, "", point.Ref())
					testcheck.NoError(t, snapshotErr)
					candidates, selectionErr := framehost.Candidates(snapshot, point)
					testcheck.NoError(t, selectionErr)
					selection, selectionErr := framehost.Select(snapshot, point, "original", candidates...)
					testcheck.NoError(t, selectionErr)
					plan, err = framehost.Capture(snapshot, selection.Ref())
				}
				testcheck.NoError(t, err)
				owner := frame.NewLifetime(t.Context())
				defer owner.Close(context.Background())
				use, err := host.Acquire(ctx, plan, framehost.UseConfig{Owner: owner, Scope: grant})
				testcheck.NoError(t, err)
				defer use.Close(context.Background())
				originalContext := use.Context()
				if scenario.draining {
					testcheck.NoError(t, host.RetireInstance(ctx, instanceID))
				}
				testcheck.NoError(t, host.Disable(ctx, "provider", nil))
				synctest.Wait()
				select {
				case <-originalContext.Done():
				default:
					t.Error("revoked original installation scope retained its Use")
					return
				}
				if !errors.Is(context.Cause(originalContext), framehost.ErrFenced) {
					t.Fatal("Use lost its original scope fence")
				}
				if outcome, err := use.WaitRetired(ctx); !outcome.Released || err != nil {
					t.Fatalf("revoked Use did not retire: %+v, %v", outcome, err)
				}
				if err := host.WaitInstanceRetired(ctx, instanceID); err != nil || cleanups.Load() != 1 {
					t.Fatalf("original instance retained or repeated cleanup: cleanups=%d error=%v", cleanups.Load(), err)
				}
			})
		})
	}
}

func TestInstallationScopeFenceKeepsOriginalFailedSettlement(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := testContext(t)
		failure := errors.New("original settlement acknowledgement lost")
		protection := &reservedUseProtection{failures: 1, failure: failure, releases: make(chan recordedUseRelease, 2)}
		host := testHost(t, framehost.Config{Authority: protectionAuthority(protection)})
		var grant framehost.ScopeGrant
		var instanceID string
		var cleanups atomic.Int32
		plugin := installNative(t, host, "provider", frame.Unit{
			Declaration: frame.UnitDeclaration{ID: "main", Profile: frame.NativeGo},
			Setup: func(_ context.Context, setup frame.Setup) ([]frame.ExportValue, error) {
				grant, instanceID = setup.(framehost.Setup).ScopeGrant(), setup.InstanceID()
				_, err := setup.Cleanup("original provider", func() error { cleanups.Add(1); return nil })
				return nil, err
			},
		})
		root := frame.UnitRef{InstallationID: "provider", Release: plugin.Revision(), UnitID: "main"}
		_, err := activate(ctx, host, unitRoot(root))
		testcheck.NoError(t, err)
		plan, err := host.Plan(ctx, framehost.PlanRequest{Realm: "realm", UnitRoots: []frame.UnitRef{root}})
		testcheck.NoError(t, err)
		owner := frame.NewLifetime(t.Context())
		defer owner.Close(context.Background())
		use, err := host.Acquire(ctx, plan, framehost.UseConfig{Owner: owner, Scope: grant, ExecutionID: "original-execution"})
		testcheck.NoError(t, err)
		defer use.Close(context.Background())
		originalContext := use.Context()
		protection.approval.Instances[0] = "changed-after-approval"
		testcheck.NoError(t, host.Disable(ctx, "provider", nil))
		synctest.Wait()
		select {
		case <-originalContext.Done():
		default:
			t.Error("original scope fence did not start Use settlement")
			return
		}
		if protection.releaseCalls.Load() != 1 || cleanups.Load() != 0 || !errors.Is(host.Admission().RecoveryError(), failure) {
			t.Fatalf("failed settlement retried or released its provider: calls=%d cleanups=%d", protection.releaseCalls.Load(), cleanups.Load())
		}
		original, err := use.Lifetime().BeginClose(frame.ErrClosed).WaitReleased(ctx)
		if !original.Released || err != nil {
			t.Fatalf("scope exit lost its physical proof: %+v, %v", original, err)
		}
		first := <-protection.releases
		if first.proof.CloseID != original.ID || !slices.Equal(first.approval.Instances, []string{instanceID}) {
			t.Fatalf("release lost its original approval or proof: %+v", first)
		}
		first.approval.Binding.Units[0].Source.UnitID = "changed-after-settlement"
		if outcome, err := host.Close(ctx); !outcome.Released || err != nil {
			t.Fatalf("explicit Host close did not settle the original Use: %+v, %v", outcome, err)
		}
		if outcome, err := use.WaitRetired(ctx); !outcome.Released || outcome.ID != original.ID || err != nil {
			t.Fatalf("settlement replaced the original exit: %+v, %v", outcome, err)
		}
		if err := host.WaitInstanceRetired(ctx, instanceID); err != nil || cleanups.Load() != 1 || protection.releaseCalls.Load() != 2 {
			t.Fatalf("original cleanup or retry count changed: cleanups=%d calls=%d error=%v", cleanups.Load(), protection.releaseCalls.Load(), err)
		}
		retry := <-protection.releases
		if retry.approval.ID != use.ID() || retry.proof != first.proof || retry.approval.Binding.Units[0].Source != root {
			t.Fatalf("retry settled another approval or proof: %+v", retry)
		}
	})
}

func TestUseRetiresAfterOriginalAuthorityCancellation(t *testing.T) {
	for _, scenario := range []struct {
		name        string
		authority   string
		settleFails bool
	}{
		{name: "host", authority: "host"},
		{name: "owner", authority: "owner"},
		{name: "instance", authority: "instance"},
		{name: "provider", authority: "provider"},
		{name: "host with settlement failure", authority: "host", settleFails: true},
		{name: "owner with settlement failure", authority: "owner", settleFails: true},
		{name: "instance with settlement failure", authority: "instance", settleFails: true},
		{name: "provider with settlement failure", authority: "provider", settleFails: true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx := testContext(t)
				protection := &reservedUseProtection{failure: errors.New("original settlement failed"), releases: make(chan recordedUseRelease, 2)}
				if scenario.settleFails {
					protection.failures = 1
				}
				hostLifetime := frame.NewLifetime(t.Context())
				host := testHost(t, framehost.Config{Lifetime: hostLifetime, Authority: protectionAuthority(protection)})
				input, err := frame.NewContract[string]("execution.original", "1")
				testcheck.NoError(t, err)
				testcheck.NoError(t, host.Register(input))
				var providerLifetime, instanceLifetime frame.Lifetime
				var cleanups atomic.Int32
				provider := installNative(t, host, "provider", frame.Unit{
					Declaration: frame.UnitDeclaration{ID: "main", Profile: frame.NativeGo, Exports: []frame.ExportDeclaration{{Name: "value", Contract: input.Ref()}}},
					Setup: func(_ context.Context, setup frame.Setup) ([]frame.ExportValue, error) {
						providerLifetime = setup.Lifetime()
						_, err := setup.Cleanup("original provider", func() error { cleanups.Add(1); return nil })
						return []frame.ExportValue{frame.Export("value", input).Value("original")}, err
					},
				})
				consumer := installNative(t, host, "consumer", frame.Unit{
					Declaration: frame.UnitDeclaration{ID: "main", Profile: frame.NativeGo, Imports: []frame.ImportDeclaration{{Slot: "input", Contract: input.Ref(), Fixed: []frame.ExportRef{source("provider", provider, "main", "value", input.Ref())}}}},
					Setup: func(_ context.Context, setup frame.Setup) ([]frame.ExportValue, error) {
						instanceLifetime = setup.Lifetime()
						_, err := setup.Cleanup("original consumer", func() error { cleanups.Add(1); return nil })
						return nil, err
					},
				})
				owner, grant := ownerAndScope(t, host)
				root := frame.UnitRef{InstallationID: "consumer", Release: consumer.Revision(), UnitID: "main"}
				use, err := acquire(ctx, host, framehost.PlanRequest{Realm: "realm", UnitRoots: []frame.UnitRef{root}}, framehost.UseConfig{Owner: owner, Scope: grant, ExecutionID: "original-execution"})
				testcheck.NoError(t, err)
				defer use.Close(context.Background())
				originalContext := use.Context()
				stopped := instanceLifetime
				switch scenario.authority {
				case "host":
					stopped = hostLifetime
				case "owner":
					stopped = owner
				case "provider":
					stopped = providerLifetime
				}
				cause := errors.New("original execution stopped")
				stopped.Cancel(cause)
				synctest.Wait()
				select {
				case <-originalContext.Done():
				default:
					t.Error("ended execution kept its original Use open")
					return
				}
				if !errors.Is(context.Cause(originalContext), cause) || protection.releaseCalls.Load() != 1 {
					t.Fatalf("execution cancellation lost original cause or settlement: calls=%d", protection.releaseCalls.Load())
				}
				if scenario.settleFails && (cleanups.Load() != 0 || !errors.Is(host.Admission().RecoveryError(), protection.failure)) {
					t.Fatal("failed original settlement released its held execution")
				}
				original, err := use.Lifetime().BeginClose(frame.ErrClosed).WaitReleased(ctx)
				if !original.Released || err != nil {
					t.Fatalf("original Use resource exit: %+v, %v", original, err)
				}
				if outcome, err := host.Close(ctx); !outcome.Released || err != nil {
					t.Fatalf("original execution retirement: %+v, %v", outcome, err)
				}
				expectedReleases := int64(1)
				if scenario.settleFails {
					expectedReleases++
				}
				if cleanups.Load() != 2 || protection.releaseCalls.Load() != expectedReleases {
					t.Fatalf("original cleanup or settlement repeated: cleanups=%d settlements=%d", cleanups.Load(), protection.releaseCalls.Load())
				}
				for range expectedReleases {
					release := <-protection.releases
					if release.approval.ID != use.ID() || release.proof.CloseID != original.ID {
						t.Fatalf("settlement replaced its original approval or exit: %+v", release)
					}
				}
			})
		})
	}
}

func TestHostOwnedUseConsumesOneResource(t *testing.T) {
	ctx := testContext(t)
	lifetime, err := frame.NewLifetimeWithLimits(t.Context(), frame.LifetimeLimits{MaxResources: 2})
	testcheck.NoError(t, err)
	host := testHost(t, framehost.Config{Lifetime: lifetime})
	root, cleanups := installCleanupProbe(t, host, "worker", "worker")
	grant, err := host.Admission().OpenScope(ctx, "caller")
	testcheck.NoError(t, err)
	use, err := acquire(ctx, host, unitRoot(root), framehost.UseConfig{Owner: lifetime, Scope: grant})
	testcheck.ErrorIs(t, err, nil, "one instance and its host-owned use exceeded two resources")
	if outcome, err := use.Close(ctx); err != nil || !outcome.Released {
		t.Fatalf("host-owned use did not release: %+v, %v", outcome, err)
	}
	testcheck.NoError(t, host.Retire(ctx, "worker"))
	testcheck.NoError(t, host.WaitRetired(ctx, "worker"))
	if cleanups.Load() != 1 {
		t.Fatalf("original instance closed %d times", cleanups.Load())
	}
}

type reservedUseProtection struct {
	approve      func() (framehost.CommitState, error)
	approval     framehost.UseApproval
	approvals    atomic.Int64
	releaseCalls atomic.Int64
	failures     int64
	failure      error
	releases     chan recordedUseRelease
}

func (p *reservedUseProtection) ApproveUse(_ context.Context, approval framehost.UseApproval) (framehost.CommitState, error) {
	p.approvals.Add(1)
	p.approval = approval
	if p.approve != nil {
		return p.approve()
	}
	return framehost.Committed, nil
}

func (p *reservedUseProtection) SettleUse(_ context.Context, approval framehost.UseApproval, proof frame.ReleaseProof) error {
	calls := p.releaseCalls.Add(1)
	p.releases <- recordedUseRelease{approval: approval, proof: proof}
	if calls <= p.failures {
		return p.failure
	}
	return nil
}

func TestUnpublishedUseKeepsItsOriginalSettlement(t *testing.T) {
	for _, scenario := range []struct {
		name      string
		hostOwned bool
		closeHost bool
	}{
		{name: "owner closes during approval"},
		{name: "host closes during approval", closeHost: true},
		{name: "host-owned use closes during approval", hostOwned: true, closeHost: true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				lifetime, err := frame.NewLifetimeWithLimits(t.Context(), frame.LifetimeLimits{MaxResources: 2})
				testcheck.NoError(t, err)
				owner := lifetime
				if !scenario.hostOwned {
					owner = frame.NewLifetime(t.Context())
				}
				failure := errors.New("temporary use release failure")
				protection := &reservedUseProtection{failures: 2, failure: failure, releases: make(chan recordedUseRelease, 3)}
				protection.approve = func() (framehost.CommitState, error) {
					if scenario.closeHost {
						lifetime.BeginClose(frame.ErrClosed)
					} else {
						owner.BeginClose(frame.ErrClosed)
					}
					return framehost.Committed, nil
				}
				host, err := framehost.New(t.Context(), framehost.Config{Lifetime: lifetime, Authority: protectionAuthority(protection), Limits: framehost.Limits{MaxUses: 1}})
				testcheck.NoError(t, err)
				root, cleanups := installCleanupProbe(t, host, "provider", "original provider")
				scope, err := host.Admission().OpenScope(t.Context(), "consumer")
				testcheck.NoError(t, err)
				use, err := acquire(t.Context(), host, framehost.PlanRequest{Realm: "realm", UnitRoots: []frame.UnitRef{root}}, framehost.UseConfig{Owner: owner, Scope: scope, ExecutionID: "original-execution"})
				if use.Valid() || !errors.Is(err, frame.ErrClosed) {
					t.Errorf("closed owner published its grant: %v, %v", use, err)
				}
				synctest.Wait()
				if calls := protection.releaseCalls.Load(); calls != 1 || cleanups.Load() != 0 {
					t.Errorf("unpublished settlement was retried or released early: calls=%d, cleanups=%d", calls, cleanups.Load())
				}
				testcheck.ErrorIs(t, host.Admission().RecoveryError(), framehost.ErrRecoveryRequired, "failed release left admission open")
				testcheck.NoError(t, host.Admission().Recover(t.Context(), func(context.Context) error { return nil }))
				outcome, err := host.Close(testContext(t))
				synctest.Wait()
				if outcome.Released || !errors.Is(err, failure) || protection.releaseCalls.Load() != 2 || cleanups.Load() != 0 {
					t.Errorf("one close did not preserve exactly its failed attempt: %+v, %v, calls=%d, cleanups=%d", outcome, err, protection.releaseCalls.Load(), cleanups.Load())
				}
				testcheck.NoError(t, host.Admission().Recover(t.Context(), func(context.Context) error { return nil }))
				outcome, err = host.Close(testContext(t))
				if !outcome.Released || err != nil && !errors.Is(err, frame.ErrCloseFailed) {
					t.Errorf("host could not retire its original unpublished use: %+v, %v", outcome, err)
				}
				synctest.Wait()
				if protection.approvals.Load() != 1 || protection.releaseCalls.Load() != 3 || cleanups.Load() != 1 {
					t.Errorf("recovery replaced or repeated the original operation: approvals=%d, releases=%d, cleanups=%d", protection.approvals.Load(), protection.releaseCalls.Load(), cleanups.Load())
				}
				var original frame.ReleaseProof
				for range 3 {
					release := <-protection.releases
					if original.CloseID == 0 {
						original = release.proof
					}
					if release.approval.ID != protection.approval.ID || release.proof != original || release.proof.CloseID == 0 {
						t.Errorf("recovery changed the original approval or proof: %+v", release)
					}
				}
				if outcome, err := owner.Close(testContext(t)); !outcome.Released || err != nil && !errors.Is(err, frame.ErrCloseFailed) {
					t.Errorf("original owner stayed pending: %+v, %v", outcome, err)
				}
			})
		})
	}
}

func TestARefusedAcquisitionReturnsAfterItsSettlement(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(testContext(t))
		defer cancel()
		protection := &reservedUseProtection{releases: make(chan recordedUseRelease)}
		protection.approve = func() (framehost.CommitState, error) {
			cancel()
			return framehost.Committed, nil
		}
		host := testHost(t, framehost.Config{Authority: protectionAuthority(protection)})
		root, _ := installCleanupProbe(t, host, "provider", "provider resource")
		owner, scope := ownerAndScope(t, host)
		refused := make(chan error, 1)
		go func() {
			_, err := acquire(ctx, host, framehost.PlanRequest{Realm: "realm", UnitRoots: []frame.UnitRef{root}}, framehost.UseConfig{Owner: owner, Scope: scope, ExecutionID: "execution"})
			refused <- err
		}()
		synctest.Wait()
		if len(refused) != 0 {
			t.Error("the acquisition was refused before its approval was settled")
		}
		<-protection.releases
		testcheck.ErrorIs(t, <-refused, context.Canceled, "acquisition that was cancelled after its approval")
	})
}

func TestUseReservesLocalCapacityBeforeProtection(t *testing.T) {
	for _, hostFull := range []bool{false, true} {
		name := "owner capacity"
		if hostFull {
			name = "host capacity"
		}
		t.Run(name, func(t *testing.T) {
			hostLimit := 2
			if hostFull {
				hostLimit = 1
			}
			lifetime, err := frame.NewLifetimeWithLimits(t.Context(), frame.LifetimeLimits{MaxResources: hostLimit})
			testcheck.NoError(t, err)
			protection := &reservedUseProtection{releases: make(chan recordedUseRelease, 1)}
			host := testHost(t, framehost.Config{Lifetime: lifetime, Authority: protectionAuthority(protection)})
			owner, err := frame.NewLifetimeWithLimits(t.Context(), frame.LifetimeLimits{MaxResources: 1})
			testcheck.NoError(t, err)
			if !hostFull {
				_, err := owner.Cleanup("occupied", func() error { return nil })
				testcheck.NoError(t, err)
			}
			plugin := installNative(t, host, "provider", frame.Unit{
				Declaration: frame.UnitDeclaration{ID: "main", Profile: frame.NativeGo},
				Setup:       func(context.Context, frame.Setup) ([]frame.ExportValue, error) { return nil, nil },
			})
			scope, err := host.Admission().OpenScope(t.Context(), "consumer")
			testcheck.NoError(t, err)
			root := frame.UnitRef{InstallationID: "provider", Release: plugin.Revision(), UnitID: "main"}
			use, err := acquire(t.Context(), host, framehost.PlanRequest{Realm: "realm", UnitRoots: []frame.UnitRef{root}}, framehost.UseConfig{Owner: owner, Scope: scope, ExecutionID: "original-execution"})
			if use.Valid() || !errors.Is(err, frame.ErrCapacity) || protection.approvals.Load() != 0 {
				t.Fatalf("protection preceded its local capacity: %v, %v, approvals=%d", use, err, protection.approvals.Load())
			}
			if outcome, err := owner.Close(testContext(t)); err != nil || !outcome.Released {
				t.Fatalf("refused reservation leaked owner resources: %+v, %v", outcome, err)
			}
			if outcome, err := host.Close(testContext(t)); err != nil || !outcome.Released {
				t.Fatalf("refused reservation retained its provider: %+v, %v", outcome, err)
			}
			testcheck.Equal(t, protection.releaseCalls.Load(), 0, "unapproved use attempted durable release")
		})
	}
}

func TestInvalidUseIdentityIsRejectedBeforePreparation(t *testing.T) {
	for _, test := range []struct {
		name      string
		realm     framehost.RealmID
		execution string
	}{
		{"realm", "invalid realm", "execution"},
		{"execution", "realm", "invalid execution"},
		{"execution without a realm", "", "execution"},
	} {
		t.Run(test.name, func(t *testing.T) {
			protection := &useRetirementProtection{approve: func() (framehost.CommitState, error) { return framehost.Committed, nil }, releases: make(chan recordedUseRelease, 1)}
			host := testHost(t, framehost.Config{Authority: protectionAuthority(protection)})
			var prepared atomic.Int32
			plugin := installNative(t, host, "provider", frame.Unit{
				Declaration: frame.UnitDeclaration{ID: "main", Profile: frame.NativeGo},
				Setup: func(context.Context, frame.Setup) ([]frame.ExportValue, error) {
					prepared.Add(1)
					return nil, nil
				},
			})
			owner, scope := ownerAndScope(t, host)
			root := frame.UnitRef{InstallationID: "provider", Release: plugin.Revision(), UnitID: "main"}
			use, err := acquire(t.Context(), host, framehost.PlanRequest{Realm: test.realm, UnitRoots: []frame.UnitRef{root}}, framehost.UseConfig{Owner: owner, Scope: scope, ExecutionID: test.execution})
			if use.Valid() || !errors.Is(err, frame.ErrInvalid) {
				t.Fatalf("invalid use identity was admitted: %v", err)
			}
			if prepared.Load() != 0 {
				t.Fatalf("invalid use identity started %d plugin preparations", prepared.Load())
			}
		})
	}
}

func TestUseAdmissionReadsOriginalOwners(t *testing.T) {
	for _, authority := range []string{"host", "owner", "instance", "provider", "draining"} {
		t.Run(authority, func(t *testing.T) {
			ctx := testContext(t)
			lifetime := frame.NewLifetime(t.Context())
			host := testHost(t, framehost.Config{Lifetime: lifetime})
			owner, scope := ownerAndScope(t, host)
			input, err := frame.NewContract[string]("original.input", "1")
			testcheck.NoError(t, err)
			output, err := frame.NewContract[func() string]("original.output", "1")
			testcheck.NoError(t, err)
			testcheck.NoError(t, host.Register(input, output))
			var providerLifetime, instanceLifetime frame.Lifetime
			provider := installNative(t, host, "provider", frame.Unit{
				Declaration: frame.UnitDeclaration{ID: "main", Profile: frame.NativeGo, Exports: []frame.ExportDeclaration{{Name: "value", Contract: input.Ref()}}},
				Setup: func(_ context.Context, setup frame.Setup) ([]frame.ExportValue, error) {
					providerLifetime = setup.Lifetime()
					return []frame.ExportValue{frame.Export("value", input).Value("original")}, nil
				},
			})
			var calls atomic.Int32
			consumer := installNative(t, host, "consumer", frame.Unit{
				Declaration: frame.UnitDeclaration{ID: "main", Profile: frame.NativeGo,
					Imports: []frame.ImportDeclaration{{Slot: "input", Contract: input.Ref(), Fixed: []frame.ExportRef{source("provider", provider, "main", "value", input.Ref())}}}, Exports: []frame.ExportDeclaration{{Name: "call", Contract: output.Ref()}},
				},
				Setup: func(_ context.Context, setup frame.Setup) ([]frame.ExportValue, error) {
					instanceLifetime = setup.Lifetime()
					value, err := frame.Required("input", input).Get(setup)
					return []frame.ExportValue{frame.Export("call", output).Value(func() string { calls.Add(1); return value })}, err
				},
			})
			root := source("consumer", consumer, "main", "call", output.Ref())
			plan, err := host.Plan(ctx, exportRoots(root))
			testcheck.NoError(t, err)
			use, err := host.Acquire(ctx, plan, framehost.UseConfig{Owner: owner, Scope: scope})
			testcheck.NoError(t, err)
			cause := errors.New("original authority cancelled")
			switch authority {
			case "host":
				lifetime.Cancel(cause)
			case "owner":
				owner.Cancel(cause)
			case "instance":
				instanceLifetime.Cancel(cause)
			case "provider":
				providerLifetime.Cancel(cause)
			case "draining":
				testcheck.NoError(t, host.Retire(ctx, "consumer"))
			}
			validation := host.ValidateUse(ctx, use)
			err = framehost.BorrowExport(ctx, use, root, func(_ context.Context, call func() string) error {
				if got := call(); got != "original" {
					t.Fatalf("borrow replaced its original value: %q", got)
				}
				return nil
			})
			if authority == "draining" {
				if validation != nil || err != nil || calls.Load() != 1 {
					t.Errorf("retirement invalidated an original borrow while draining: validation=%v borrow=%v calls=%d", validation, err, calls.Load())
				}
			} else if !errors.Is(validation, frame.ErrClosed) || !errors.Is(err, frame.ErrClosed) || calls.Load() != 0 {
				t.Errorf("cancelled original authority still admitted plugin work: validation=%v borrow=%v calls=%d", validation, err, calls.Load())
			}
			if outcome, err := use.Close(ctx); !outcome.Released || err != nil {
				t.Fatalf("original Use could not retire: %+v, %v", outcome, err)
			}
		})
	}
}

func TestUseGrantRechecksRuntimeAfterApproval(t *testing.T) {
	for _, providerCancels := range []bool{false, true} {
		name := "instance"
		if providerCancels {
			name = "provider"
		}
		t.Run(name, func(t *testing.T) {
			ctx := testContext(t)
			protection := &useRetirementProtection{releases: make(chan recordedUseRelease, 1)}
			host := testHost(t, framehost.Config{Authority: protectionAuthority(protection)})
			input, err := frame.NewContract[string]("approval.input", "1")
			testcheck.NoError(t, err)
			testcheck.NoError(t, host.Register(input))
			var providerLifetime, instanceLifetime frame.Lifetime
			provider := installNative(t, host, "provider", frame.Unit{
				Declaration: frame.UnitDeclaration{ID: "main", Profile: frame.NativeGo, Exports: []frame.ExportDeclaration{{Name: "value", Contract: input.Ref()}}},
				Setup: func(_ context.Context, setup frame.Setup) ([]frame.ExportValue, error) {
					providerLifetime = setup.Lifetime()
					return []frame.ExportValue{frame.Export("value", input).Value("original")}, nil
				},
			})
			consumer := installNative(t, host, "consumer", frame.Unit{
				Declaration: frame.UnitDeclaration{ID: "main", Profile: frame.NativeGo, Imports: []frame.ImportDeclaration{{Slot: "input", Contract: input.Ref(), Fixed: []frame.ExportRef{source("provider", provider, "main", "value", input.Ref())}}}},
				Setup: func(_ context.Context, setup frame.Setup) ([]frame.ExportValue, error) {
					instanceLifetime = setup.Lifetime()
					return nil, nil
				},
			})
			protection.approve = func() (framehost.CommitState, error) {
				cancelled := instanceLifetime
				if providerCancels {
					cancelled = providerLifetime
				}
				cancelled.Cancel(errors.New("original runtime stopped during approval"))
				return framehost.Committed, nil
			}
			owner, scope := ownerAndScope(t, host)
			use, err := acquire(ctx, host, framehost.PlanRequest{Realm: "approval", UnitRoots: []frame.UnitRef{{InstallationID: "consumer", Release: consumer.Revision(), UnitID: "main"}}}, framehost.UseConfig{Owner: owner, Scope: scope, ExecutionID: "original-execution"})
			if use.Valid() || !errors.Is(err, frame.ErrClosed) {
				if use.Valid() {
					_, _ = use.Close(ctx)
				}
				t.Fatalf("approval published a Use after its original runtime stopped: %v, %v", use, err)
			}
			released := testcheck.Await(t, ctx, protection.releases, "protection.releases")
			if released.approval.ID != protection.approval.ID || released.proof.CloseID == 0 {
				t.Fatalf("refused handoff did not settle its original approval: %+v", released)
			}
		})
	}
}

func TestCaptureRespectsOriginalProviderGrantAndWithdrawal(t *testing.T) {
	for _, transitive := range []bool{false, true} {
		name := "direct"
		if transitive {
			name = "transitive"
		}
		t.Run(name, func(t *testing.T) {
			ctx := testContext(t)
			host := testHost(t, framehost.Config{})
			input, err := frame.NewContract[string]("draining.input", "1")
			testcheck.NoError(t, err)
			output, err := frame.NewContract[func() string]("draining.output", "1")
			testcheck.NoError(t, err)
			testcheck.NoError(t, host.Register(input, output))
			owner, scope := ownerAndScope(t, host)
			config := framehost.UseConfig{Owner: owner, Scope: scope}
			var cleanups atomic.Int32
			provider := installNative(t, host, "provider", frame.Unit{
				Declaration: frame.UnitDeclaration{ID: "main", Profile: frame.NativeGo, Exports: []frame.ExportDeclaration{{Name: "value", Contract: input.Ref()}}},
				Setup: func(_ context.Context, setup frame.Setup) ([]frame.ExportValue, error) {
					if setup.(framehost.Setup).ScopeGrant() != scope {
						return nil, framehost.ErrFenced
					}
					_, err := setup.Cleanup("original provider", func() error { cleanups.Add(1); return nil })
					return []frame.ExportValue{frame.Export("value", input).Value("original")}, err
				},
			})
			dependency := source("provider", provider, "main", "value", input.Ref())
			running, err := start(ctx, host, scope, dependency.UnitRef)
			testcheck.NoError(t, err)
			if transitive {
				middle := installNative(t, host, "middle", frame.Unit{
					Declaration: frame.UnitDeclaration{ID: "main", Profile: frame.NativeGo, Imports: []frame.ImportDeclaration{{Slot: "input", Contract: input.Ref(), Fixed: []frame.ExportRef{dependency}}}, Exports: []frame.ExportDeclaration{{Name: "value", Contract: input.Ref()}}},
					Setup: func(_ context.Context, setup frame.Setup) ([]frame.ExportValue, error) {
						value, err := frame.Required("input", input).Get(setup)
						return []frame.ExportValue{frame.Export("value", input).Value(value)}, err
					},
				})
				dependency = source("middle", middle, "main", "value", input.Ref())
			}
			consumer := installNative(t, host, "consumer", frame.Unit{
				Declaration: frame.UnitDeclaration{ID: "main", Profile: frame.NativeGo, Imports: []frame.ImportDeclaration{{Slot: "input", Contract: input.Ref(), Fixed: []frame.ExportRef{dependency}}}, Exports: []frame.ExportDeclaration{{Name: "read", Contract: output.Ref()}}},
				Setup: func(_ context.Context, setup frame.Setup) ([]frame.ExportValue, error) {
					value, err := frame.Required("input", input).Get(setup)
					return []frame.ExportValue{frame.Export("read", output).Value(func() string { return value })}, err
				},
			})
			root := source("consumer", consumer, "main", "read", output.Ref())
			initial, err := acquire(ctx, host, unitRoot(root.UnitRef), config)
			testcheck.NoError(t, err)
			_, err = initial.Close(ctx)
			testcheck.NoError(t, err)
			snapshot, err := host.Snapshot(ctx, "", output.Ref())
			testcheck.NoError(t, err)
			candidates, err := snapshot.Candidates(output.Ref())
			testcheck.NoError(t, err)
			selection, err := framehost.SelectRefs(snapshot, output.Ref(), "original", candidates...)
			testcheck.NoError(t, err)
			plan, err := framehost.Capture(snapshot, selection)
			testcheck.NoError(t, err)
			other, err := host.Admission().OpenScope(ctx, "another-caller")
			testcheck.NoError(t, err)
			foreign, err := host.Acquire(ctx, plan, framehost.UseConfig{Owner: owner, Scope: other})
			if foreign.Valid() || !errors.Is(err, framehost.ErrFenced) {
				t.Errorf("captured consumer lent its provider's start grant: use=%v error=%v", foreign.Valid(), err)
			}
			original, err := host.Acquire(ctx, plan, config)
			testcheck.NoError(t, err)
			defer original.Close(context.Background())
			ref, err := original.RootInstance(ctx, root.UnitRef)
			testcheck.NoError(t, err)
			if transitive {
				stopped, cancel := context.WithCancel(ctx)
				cancel()
				testcheck.ErrorIs(t, running.Stop(stopped), context.Canceled, "Stop released a held provider")
			} else {
				testcheck.NoError(t, host.RetireInstance(ctx, running.ID()))
			}
			select {
			case <-ref.Withdrawn:
			default:
				t.Fatal("consumer still advertised after its provider stopped admitting Uses")
			}
			if next, err := host.Acquire(ctx, plan, config); next.Valid() || !errors.Is(err, framehost.ErrStaleBinding) {
				if next.Valid() {
					defer next.Close(context.Background())
				}
				t.Errorf("captured admission extended an original draining provider: use=%v error=%v", next, err)
			}
			if next, err := acquire(ctx, host, unitRoot(root.UnitRef), config); next.Valid() || err == nil {
				if next.Valid() {
					defer next.Close(context.Background())
				}
				t.Errorf("declaration admission extended an original draining provider: use=%v error=%v", next, err)
			}
			if err := framehost.BorrowExport(ctx, original, root, func(_ context.Context, read func() string) error {
				if value := read(); value != "original" {
					t.Errorf("original borrow changed its provider: %q", value)
				}
				return nil
			}); err != nil || cleanups.Load() != 0 {
				t.Fatalf("withdrawal invalidated an already accepted borrow: cleanups=%d error=%v", cleanups.Load(), err)
			}
			_, err = original.Close(ctx)
			testcheck.NoError(t, err)
			testcheck.NoError(t, running.Stop(ctx))
			testcheck.NoError(t, host.WaitInstanceRetired(ctx, ref.ID))
			if cleanups.Load() != 1 {
				t.Fatalf("provider cleanups after consumer exit = %d", cleanups.Load())
			}
		})
	}
}

func TestRootWithdrawalPrecedesReleaseAndCannotFollowASuccessor(t *testing.T) {
	ctx := testContext(t)
	host := testHost(t, framehost.Config{})
	plugin := installNative(t, host, "generation", frame.Unit{
		Declaration: frame.UnitDeclaration{ID: "main", Profile: frame.NativeGo},
		Setup:       func(context.Context, frame.Setup) ([]frame.ExportValue, error) { return nil, nil },
	})
	root := frame.UnitRef{InstallationID: "generation", Release: plugin.Revision(), UnitID: "main"}
	owner, scope := ownerAndScope(t, host)
	acquire := func() (framehost.Use, framehost.InstanceRef) {
		t.Helper()
		use, err := acquire(ctx, host, unitRoot(root), framehost.UseConfig{Owner: owner, Scope: scope})
		testcheck.NoError(t, err)
		ref, err := use.RootInstance(ctx, root)
		testcheck.NoError(t, err)
		return use, ref
	}
	original, ref := acquire()
	other := root
	other.UnitID = "another"
	_, err := original.RootInstance(ctx, other)
	testcheck.ErrorIs(t, err, framehost.ErrStaleBinding, "unheld root")
	testcheck.NoError(t, host.WaitUnitDrain(ctx, "", root.InstallationID, root.UnitID))
	testcheck.NoError(t, host.RetireInstance(ctx, ref.ID))
	select {
	case <-ref.Withdrawn:
	case <-ctx.Done():
		t.Fatal("withdrawal waited for the Use it must notify")
	}
	testcheck.NoError(t, host.ValidateUse(ctx, original))
	stopped, stop := context.WithCancel(ctx)
	stop()
	testcheck.ErrorIs(t, host.WaitUnitDrain(stopped, "", root.InstallationID, root.UnitID), context.Canceled, "held execution released its slot")
	_, err = original.Close(ctx)
	testcheck.NoError(t, err)
	testcheck.NoError(t, host.WaitUnitDrain(ctx, "", root.InstallationID, root.UnitID))
	next, successor := acquire()
	if ref.ID == successor.ID {
		t.Fatal("successor reused the original identity")
	}
	testcheck.NoError(t, host.WaitInstanceRetired(ctx, ref.ID))
	_, err = original.RootInstance(ctx, root)
	testcheck.ErrorIs(t, err, frame.ErrClosed, "retired Use found its successor")
	_, err = next.Close(ctx)
	testcheck.NoError(t, err)
	select {
	case <-successor.Withdrawn:
		t.Fatal("closing a Use withdrew its provider")
	default:
	}
}
