package host_test

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"slices"
	"strings"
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

func TestUseOwnershipIsRecheckedAfterPreparation(t *testing.T) {
	ctx := testContext(t)
	host := testHost(t, framehost.Config{})
	var originalOwner frame.Lifetime
	ownerPlugin := installNative(t, host, "owner", frame.Unit{
		Declaration: frame.UnitDeclaration{ID: "main", Profile: frame.NativeGo},
		Setup: func(_ context.Context, setup frame.Setup) ([]frame.ExportValue, error) {
			originalOwner = setup.Lifetime()
			return nil, nil
		},
	})
	ownerRoot := frame.UnitRef{InstallationID: "owner", Release: ownerPlugin.Revision(), UnitID: "main"}
	_, err := activate(ctx, host, unitRoot(ownerRoot))
	testcheck.NoError(t, err)
	_, scope := ownerAndScope(t, host)
	var reverse framehost.Use
	t.Cleanup(func() {
		if reverse.Valid() {
			if outcome, err := reverse.Close(ctx); !outcome.Released || err != nil {
				t.Errorf("original reverse use did not retire: %+v, %v", outcome, err)
			}
		}
	})
	consumer := installNative(t, host, "consumer", frame.Unit{
		Declaration: frame.UnitDeclaration{ID: "main", Profile: frame.NativeGo},
		Setup: func(ctx context.Context, setup frame.Setup) ([]frame.ExportValue, error) {
			var err error
			reverse, err = acquire(ctx, host, unitRoot(ownerRoot), framehost.UseConfig{Owner: setup.Lifetime(), Scope: scope})
			return nil, err
		},
	})
	root := frame.UnitRef{InstallationID: "consumer", Release: consumer.Revision(), UnitID: "main"}
	use, err := acquire(ctx, host, unitRoot(root), framehost.UseConfig{Owner: originalOwner, Scope: scope})
	if use.Valid() || !errors.Is(err, framehost.ErrDependencyCycle) {
		t.Fatalf("preparation introduced an accepted ownership cycle: valid=%v, error=%v", use.Valid(), err)
	}
	if !reverse.Valid() {
		t.Fatal("preparation did not create its original reverse ownership")
	}
	testcheck.ErrorIs(t, host.ValidateUse(ctx, reverse), nil, "refused handoff rewrote another accepted borrow")
	testcheck.ErrorIs(t, host.Admission().RecoveryError(), nil, "refused cyclic ownership fenced unrelated work")
}

func TestUseOwnershipBlocksReverseAcquisitionUntilRelease(t *testing.T) {
	ctx := testContext(t)
	host, err := framehost.New(ctx, framehost.Config{})
	testcheck.NoError(t, err)
	var reverse framehost.Use
	t.Cleanup(func() {
		if reverse.Valid() {
			if outcome, err := reverse.Close(ctx); !outcome.Released || err != nil {
				t.Errorf("reverse use close: %+v, %v", outcome, err)
			}
		}
		if outcome, err := host.Close(ctx); !outcome.Released || err != nil && !errors.Is(err, frame.ErrCloseFailed) {
			t.Errorf("host close: %+v, %v", outcome, err)
		}
	})
	var left, right frame.Lifetime
	plugin := installNative(t, host, "owners", frame.Unit{
		Declaration: frame.UnitDeclaration{ID: "left", Profile: frame.NativeGo},
		Setup: func(_ context.Context, setup frame.Setup) ([]frame.ExportValue, error) {
			left = setup.Lifetime()
			return nil, nil
		},
	}, frame.Unit{
		Declaration: frame.UnitDeclaration{ID: "right", Profile: frame.NativeGo},
		Setup: func(_ context.Context, setup frame.Setup) ([]frame.ExportValue, error) {
			right = setup.Lifetime()
			return nil, nil
		},
	})
	leftRoot := frame.UnitRef{InstallationID: "owners", Release: plugin.Revision(), UnitID: "left"}
	rightRoot := frame.UnitRef{InstallationID: "owners", Release: plugin.Revision(), UnitID: "right"}
	for _, root := range []frame.UnitRef{leftRoot, rightRoot} {
		_, err := activate(ctx, host, unitRoot(root))
		testcheck.NoError(t, err)
	}
	scope, err := host.Admission().OpenScope(ctx, "borrow")
	testcheck.NoError(t, err)
	use, err := acquire(ctx, host, unitRoot(rightRoot), framehost.UseConfig{Owner: left, Scope: scope})
	testcheck.NoError(t, err)
	var acquireErr error
	cause := &retirementDiagnostic{reenter: func() {
		reverse, acquireErr = acquire(ctx, host, unitRoot(leftRoot), framehost.UseConfig{Owner: right, Scope: scope})
	}}
	if _, err := use.Lifetime().Own(frame.Resource{Name: "diagnostic", Close: func(context.Context) (frame.ReleaseState, error) {
		return frame.ResourceReleased, cause
	}}); err != nil {
		t.Fatal(err)
	}
	if outcome, err := use.Close(ctx); !outcome.Released || !errors.Is(err, frame.ErrCloseFailed) || !errors.Is(err, cause) {
		t.Fatalf("original Use close: %+v, %v", outcome, err)
	}
	if reverse.Valid() || !errors.Is(acquireErr, framehost.ErrDependencyCycle) {
		t.Fatalf("diagnostic acquired a cyclic Use: %v", acquireErr)
	}
	testcheck.Equal(t, cause.formats.Load(), int32(1), "retirement formatted the original error again")
	reverse, err = acquire(ctx, host, unitRoot(leftRoot), framehost.UseConfig{Owner: right, Scope: scope})
	if !reverse.Valid() || err != nil {
		t.Fatalf("released edge still blocked reverse acquisition: %v", err)
	}
}

func TestDynamicUseCyclesAreRejectedWithoutRetainingInstances(t *testing.T) {
	for _, size := range []int{2, 3} {
		t.Run(fmt.Sprintf("%d-owners", size), func(t *testing.T) {
			ctx := testContext(t)
			host := testHost(t, framehost.Config{})
			owners := make([]frame.Lifetime, size)
			roots := make([]frame.UnitRef, size)
			for index := range size {
				id := frame.InstallationID(fmt.Sprintf("owner-%d", index))
				plugin := installNative(t, host, string(id), frame.Unit{
					Declaration: frame.UnitDeclaration{ID: "main", Profile: frame.NativeGo},
					Setup: func(_ context.Context, setup frame.Setup) ([]frame.ExportValue, error) {
						owners[index] = setup.Lifetime()
						return nil, nil
					},
				})
				roots[index] = frame.UnitRef{InstallationID: id, Release: plugin.Revision(), UnitID: "main"}
				_, err := activate(ctx, host, unitRoot(roots[index]))
				testcheck.NoError(t, err)
			}
			_, scope := ownerAndScope(t, host)
			for index := range size - 1 {
				_, err := acquire(ctx, host, unitRoot(roots[index+1]), framehost.UseConfig{Owner: owners[index], Scope: scope})
				testcheck.ErrorIs(t, err, nil, "acyclic ownership refused")
			}
			use, err := acquire(ctx, host, unitRoot(roots[0]), framehost.UseConfig{Owner: owners[size-1], Scope: scope})
			if use.Valid() {
				_, _ = use.Close(ctx)
			}
			if !errors.Is(err, framehost.ErrDependencyCycle) || use.Valid() {
				t.Fatalf("dynamic cycle admitted: use=%v error=%v", use, err)
			}
			for _, root := range roots {
				testcheck.NoError(t, host.Retire(ctx, root.InstallationID))
			}
			for _, root := range roots {
				if err := host.WaitRetired(ctx, root.InstallationID); err != nil {
					t.Fatalf("rejected cycle retained %s: %v", root.InstallationID, err)
				}
			}
		})
	}
}

func TestUseAdmissionRejectsOriginalOwnerCycles(t *testing.T) {
	ctx := testContext(t)
	host := testHost(t, framehost.Config{})
	service, err := frame.NewContract[string]("owner.provider", "1")
	testcheck.NoError(t, err)
	testcheck.NoError(t, host.Register(service))
	setups := make(map[frame.UnitID]frame.Setup)
	prepare := func(_ context.Context, setup frame.Setup) ([]frame.ExportValue, error) {
		setups[setup.Unit().ID] = setup
		if setup.Unit().ID == "provider" {
			return []frame.ExportValue{frame.Export("service", service).Value("value")}, nil
		}
		return nil, nil
	}
	provider := installNative(t, host, "provider", frame.Unit{
		Declaration: frame.UnitDeclaration{ID: "provider", Profile: frame.NativeGo, Exports: []frame.ExportDeclaration{{Name: "service", Contract: service.Ref()}}}, Setup: prepare,
	})
	providerSource := source("provider", provider, "provider", "service", service.Ref())
	consumer := installNative(t, host, "consumer", frame.Unit{
		Declaration: frame.UnitDeclaration{ID: "consumer", Profile: frame.NativeGo, Imports: []frame.ImportDeclaration{{Slot: "service", Contract: service.Ref(), Fixed: []frame.ExportRef{providerSource}}}}, Setup: prepare,
	})
	independent := installNative(t, host, "independent", frame.Unit{
		Declaration: frame.UnitDeclaration{ID: "independent", Profile: frame.NativeGo}, Setup: prepare,
	})
	refs := map[frame.UnitID]frame.UnitRef{
		"provider":    providerSource.UnitRef,
		"consumer":    {InstallationID: "consumer", Release: consumer.Revision(), UnitID: "consumer"},
		"independent": {InstallationID: "independent", Release: independent.Revision(), UnitID: "independent"},
	}
	activate := func(ids ...frame.UnitID) {
		t.Helper()
		for _, id := range ids {
			_, err := activate(ctx, host, unitRoot(refs[id]))
			testcheck.NoError(t, err)
		}
	}
	activate("provider", "independent")
	owner, scope := ownerAndScope(t, host)
	acquire := func(id frame.UnitID, config framehost.UseConfig) (framehost.Use, error) {
		t.Helper()
		plan, err := host.Plan(ctx, unitRoot(refs[id]))
		testcheck.NoError(t, err)
		return host.Acquire(ctx, plan, config)
	}
	for _, id := range []frame.UnitID{"provider", "consumer"} {
		if use, err := acquire(id, framehost.UseConfig{Owner: setups["provider"].Lifetime(), Scope: scope}); !errors.Is(err, framehost.ErrDependencyCycle) || use.Valid() {
			t.Fatalf("owner cycle accepted for %s: use=%v error=%v", id, use, err)
		}
	}
	// Each refusal retires the consumer instance it reserved, asynchronously.
	testcheck.NoError(t, host.WaitRetired(ctx, "consumer"))
	parent, err := acquire("independent", framehost.UseConfig{Owner: setups["provider"].Lifetime(), Scope: scope})
	testcheck.NoError(t, err)
	plan, err := host.Plan(ctx, framehost.PlanRequest{Realm: parent.Realm(), UnitRoots: []frame.UnitRef{refs["consumer"]}})
	testcheck.NoError(t, err)
	if use, err := host.AcquireChild(ctx, parent, plan); !errors.Is(err, framehost.ErrDependencyCycle) || use.Valid() {
		t.Fatalf("nested owner cycle accepted: use=%v error=%v", use, err)
	}
	_, err = parent.Close(ctx)
	testcheck.NoError(t, err)
	if _, prepared := setups["consumer"]; prepared {
		t.Fatal("refused ownership executed consumer preparation")
	}
	testcheck.NoError(t, host.WaitRetired(ctx, "consumer"))
	activate("consumer")
	for _, actualOwner := range []frame.Lifetime{owner, setups["consumer"].Lifetime()} {
		use, err := acquire("provider", framehost.UseConfig{Owner: actualOwner, Scope: scope})
		testcheck.ErrorIs(t, err, nil, "acyclic consumer ownership rejected")
		_, err = use.Close(ctx)
		testcheck.NoError(t, err)
	}
	for _, id := range []frame.UnitID{"consumer", "provider", "independent"} {
		testcheck.NoError(t, host.RetireInstance(ctx, setups[id].InstanceID()))
		if err := host.WaitInstanceRetired(ctx, setups[id].InstanceID()); err != nil {
			t.Fatalf("rejected Use retained %s: %v", id, err)
		}
	}
}

func TestUseOwnerRejectsForeignDependencyAuthority(t *testing.T) {
	ctx := testContext(t)
	first := testHost(t, framehost.Config{})
	second := testHost(t, framehost.Config{})
	var setup frame.Setup
	firstPlugin := installNative(t, first, "first", frame.Unit{
		Declaration: frame.UnitDeclaration{ID: "main", Profile: frame.NativeGo},
		Setup: func(_ context.Context, original frame.Setup) ([]frame.ExportValue, error) {
			setup = original
			return nil, nil
		},
	})
	secondPlugin := installNative(t, second, "second", frame.Unit{
		Declaration: frame.UnitDeclaration{ID: "main", Profile: frame.NativeGo},
		Setup:       func(context.Context, frame.Setup) ([]frame.ExportValue, error) { return nil, nil },
	})
	firstRoot := frame.UnitRef{InstallationID: "first", Release: firstPlugin.Revision(), UnitID: "main"}
	secondRoot := frame.UnitRef{InstallationID: "second", Release: secondPlugin.Revision(), UnitID: "main"}
	owner, firstScope := ownerAndScope(t, first)
	_, secondScope := ownerAndScope(t, second)
	firstUse, err := acquire(ctx, first, unitRoot(firstRoot), framehost.UseConfig{Owner: owner, Scope: firstScope})
	testcheck.NoError(t, err)
	secondUse, err := acquire(ctx, second, unitRoot(secondRoot), framehost.UseConfig{Owner: owner, Scope: secondScope})
	testcheck.ErrorIs(t, err, nil, "external owner could not compose independent Hosts")
	for _, foreign := range []frame.Lifetime{setup.Lifetime(), firstUse.Lifetime()} {
		use, err := acquire(ctx, second, unitRoot(secondRoot), framehost.UseConfig{Owner: foreign, Scope: secondScope})
		if use.Valid() {
			_, _ = use.Close(ctx)
		}
		if !errors.Is(err, frame.ErrInvalid) || use.Valid() {
			t.Fatalf("foreign Host lifetime became a Use owner: %v, %v", use, err)
		}
	}
	for _, use := range []framehost.Use{firstUse, secondUse} {
		if outcome, err := use.Close(ctx); err != nil || !outcome.Released {
			t.Fatalf("external owner Use did not release: %+v, %v", outcome, err)
		}
	}
}

func TestHostRejectsForeignDependencyLifetime(t *testing.T) {
	ctx := testContext(t)
	host := testHost(t, framehost.Config{})
	var lifetime frame.Lifetime
	plugin := installNative(t, host, "owner", frame.Unit{
		Declaration: frame.UnitDeclaration{ID: "main", Profile: frame.NativeGo},
		Setup: func(_ context.Context, setup frame.Setup) ([]frame.ExportValue, error) {
			lifetime = setup.Lifetime()
			return nil, nil
		},
	})
	_, err := activate(ctx, host, unitRoot(frame.UnitRef{InstallationID: "owner", Release: plugin.Revision(), UnitID: "main"}))
	testcheck.NoError(t, err)
	foreign, err := framehost.New(ctx, framehost.Config{Lifetime: lifetime})
	if foreign.Valid() {
		_, _ = foreign.Close(ctx)
	}
	if !errors.Is(err, frame.ErrInvalid) || foreign.Valid() {
		t.Fatalf("Host accepted another authority's dependency lifetime: %v, %v", foreign, err)
	}
}

func TestRetentionReadKeepsItsOwnersWhileAnotherOwnerRegisters(t *testing.T) {
	admission := framehost.NewAdmission()
	releases := []value.Digest{value.Hash(nil)}
	registerFirst := sync.OnceValue(func() error {
		return admission.RegisterUseOwner(ownerHolding("a-first", releases...))
	})
	original := framehost.UseOwner{ID: "consumer.documents", Held: func(context.Context, frame.InstallationID) ([]value.Digest, error) {
		return releases, registerFirst()
	}}
	testcheck.NoError(t, admission.RegisterUseOwner(original))
	testcheck.NoError(t, admission.RegisterUseOwner(ownerHolding("z-last", releases...)))

	for _, want := range [][]string{{original.ID, "z-last"}, {"a-first", original.ID, "z-last"}} {
		rows, err := admission.Retained(t.Context(), "installation")
		testcheck.NoError(t, err)
		var got []string
		for _, row := range rows {
			got = append(got, row.OwnerID)
		}
		if !slices.Equal(got, want) {
			t.Fatalf("retained owners = %v, want %v", got, want)
		}
	}
}

func TestUseOwnerRegistrationCapturesIdentityAndReader(t *testing.T) {
	admission := framehost.NewAdmission()
	owners := []framehost.UseOwner{
		ownerHolding("owner-z", value.Hash([]byte("z"))),
		ownerHolding("owner-a", value.Hash([]byte("a"))),
	}
	testHost(t, framehost.Config{Authority: admission, UseOwners: owners})
	clear(owners)
	got, err := admission.Retained(t.Context(), "installation")
	testcheck.NoError(t, err)
	want := []framehost.RetainedDependency{
		{OwnerID: "owner-a", Dependency: frame.ReleaseRef{InstallationID: "installation", Release: value.Hash([]byte("a"))}},
		{OwnerID: "owner-z", Dependency: frame.ReleaseRef{InstallationID: "installation", Release: value.Hash([]byte("z"))}},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("retained = %+v, want %+v", got, want)
	}
}

func TestUseApprovalConclusionOwnsSettlement(t *testing.T) {
	diagnostic := errors.New("original approval diagnostic")
	for _, scenario := range []struct {
		name       string
		state      framehost.CommitState
		err        error
		published  bool
		settles    int64
		recovery   bool
		acquireErr error
	}{
		{name: "refused", state: framehost.NotCommitted, err: frame.ErrCapacity, acquireErr: frame.ErrCapacity},
		{name: "refused without diagnostic", state: framehost.NotCommitted, acquireErr: framehost.ErrUnavailable},
		{name: "committed", state: framehost.Committed, published: true, settles: 1},
		{name: "committed with diagnostic", state: framehost.Committed, err: diagnostic, acquireErr: diagnostic, settles: 1},
		{name: "indeterminate", state: framehost.CommitIndeterminate, err: diagnostic, acquireErr: diagnostic, settles: 1, recovery: true},
		{name: "indeterminate without diagnostic", state: framehost.CommitIndeterminate, acquireErr: framehost.ErrRecoveryRequired, settles: 1, recovery: true},
		{name: "invalid conclusion", acquireErr: framehost.ErrRecoveryRequired, settles: 1, recovery: true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			protection := &reservedUseProtection{
				releases: make(chan recordedUseRelease, 1),
				approve:  func() (framehost.CommitState, error) { return scenario.state, scenario.err },
			}
			host := testHost(t, framehost.Config{Authority: protectionAuthority(protection), Limits: framehost.Limits{MaxUses: 1}})
			root, cleanups := installCleanupProbe(t, host, "provider", "original provider")
			owner, scope := ownerAndScope(t, host)
			use, err := acquire(testContext(t), host, framehost.PlanRequest{Realm: "realm", UnitRoots: []frame.UnitRef{root}}, framehost.UseConfig{Owner: owner, Scope: scope, ExecutionID: "original-execution"})
			if use.Valid() != scenario.published || !errors.Is(err, scenario.acquireErr) {
				t.Fatalf("approval conclusion: published=%v, error=%v", use.Valid(), err)
			}
			if outcome, err := owner.Close(testContext(t)); !outcome.Released || err != nil {
				t.Fatalf("original owner did not retire: %+v, %v", outcome, err)
			}
			if calls := protection.releaseCalls.Load(); calls != scenario.settles {
				t.Fatalf("settlements=%d, want %d", calls, scenario.settles)
			}
			if scenario.settles != 0 {
				release := <-protection.releases
				if release.approval.ID != protection.approval.ID || release.proof.CloseID == 0 {
					t.Errorf("settlement lost its original identity or proof: %+v", release)
				}
			}
			if recovery := host.Admission().RecoveryError(); errors.Is(recovery, framehost.ErrRecoveryRequired) != scenario.recovery {
				t.Fatalf("recovery=%v, want fenced=%v", recovery, scenario.recovery)
			}
			if protection.approvals.Load() != 1 || cleanups.Load() != 0 {
				t.Fatalf("approval repeated or shared instance retired: approvals=%d, cleanups=%d", protection.approvals.Load(), cleanups.Load())
			}
			if !scenario.recovery {
				localOwner, scope := ownerAndScope(t, host)
				local, err := acquire(testContext(t), host, unitRoot(root), framehost.UseConfig{Owner: localOwner, Scope: scope})
				testcheck.ErrorIs(t, err, nil, "concluded approval blocked subsequent admission")
				if outcome, err := local.Close(testContext(t)); !outcome.Released || err != nil {
					t.Fatalf("subsequent borrow did not retire: %+v, %v", outcome, err)
				}
			}
			if outcome, err := host.Close(testContext(t)); !outcome.Released || err != nil {
				t.Fatalf("original provider did not retire: %+v, %v", outcome, err)
			}
			if cleanups.Load() != 1 {
				t.Errorf("original instance cleanup ran %d times", cleanups.Load())
			}
		})
	}
}

func TestInterruptedUseApprovalKeepsOriginalSettlement(t *testing.T) {
	for _, interruption := range []string{"error", "panic"} {
		t.Run(interruption, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				approvalFailure := errors.New("original approval acknowledgement lost")
				settlementFailure := errors.New("original approval settlement unavailable")
				protection := &reservedUseProtection{
					failures: 2,
					failure:  settlementFailure,
					releases: make(chan recordedUseRelease, 3),
					approve: func() (framehost.CommitState, error) {
						if interruption == "panic" {
							panic(approvalFailure)
						}
						return framehost.CommitIndeterminate, approvalFailure
					},
				}
				host, err := framehost.New(t.Context(), framehost.Config{Authority: protectionAuthority(protection)})
				testcheck.NoError(t, err)
				root, cleanups := installCleanupProbe(t, host, "provider", "original provider")
				owner, scope := ownerAndScope(t, host)
				completed := make(chan struct{})
				go func() {
					defer close(completed)
					defer func() {
						recovered := recover()
						if interruption == "panic" && recovered != approvalFailure {
							t.Errorf("approval panic changed: %v", recovered)
						}
					}()
					use, err := acquire(t.Context(), host, framehost.PlanRequest{Realm: "realm", UnitRoots: []frame.UnitRef{root}}, framehost.UseConfig{Owner: owner, Scope: scope, ExecutionID: "original-execution"})
					if interruption != "error" || use.Valid() || !errors.Is(err, approvalFailure) {
						t.Errorf("interrupted approval conclusion: use=%v, error=%v", use, err)
					}
				}()
				<-completed
				synctest.Wait()
				if protection.releaseCalls.Load() != 1 || cleanups.Load() != 0 {
					t.Fatalf("unknown approval released its original owner: settlements=%d, cleanups=%d", protection.releaseCalls.Load(), cleanups.Load())
				}
				testcheck.ErrorIs(t, host.Admission().RecoveryError(), framehost.ErrRecoveryRequired, "interrupted approval left admission open")
				outcome, err := host.Close(testContext(t))
				if outcome.Released || !errors.Is(err, settlementFailure) || cleanups.Load() != 0 || protection.releaseCalls.Load() != 2 {
					t.Fatalf("failed original settlement freed its provider: %+v, %v", outcome, err)
				}
				outcome, err = host.Close(testContext(t))
				if !outcome.Released || err != nil && !errors.Is(err, frame.ErrCloseFailed) || cleanups.Load() != 1 || protection.releaseCalls.Load() != 3 {
					t.Fatalf("explicit retry did not settle original approval: %+v, %v", outcome, err)
				}
				var original frame.ReleaseProof
				for range 3 {
					release := <-protection.releases
					if original.CloseID == 0 {
						original = release.proof
					}
					if release.approval.ID != protection.approval.ID || release.proof != original || original.CloseID == 0 {
						t.Errorf("settlement replaced original identity or proof: %+v", release)
					}
				}
				testcheck.Equal(t, protection.approvals.Load(), 1, "settlement retried approval")
				if outcome, err := owner.Close(testContext(t)); !outcome.Released || err != nil && !errors.Is(err, frame.ErrCloseFailed) {
					t.Errorf("original owner remained pending: %+v, %v", outcome, err)
				}
			})
		})
	}
}

type interruptedUseRelease struct {
	release  func() error
	attempts []recordedUseRelease
}

func (*interruptedUseRelease) ApproveUse(context.Context, framehost.UseApproval) (framehost.CommitState, error) {
	return framehost.Committed, nil
}

func (p *interruptedUseRelease) SettleUse(_ context.Context, approval framehost.UseApproval, proof frame.ReleaseProof) error {
	p.attempts = append(p.attempts, recordedUseRelease{approval: approval, proof: proof})
	if len(p.attempts) == 1 {
		return p.release()
	}
	return nil
}

func TestInterruptedUseReleasePreservesUnsettledProtection(t *testing.T) {
	cause := errors.New("original release failure")
	for _, test := range []struct {
		name    string
		release func() error
		cause   error
	}{
		{name: "panic", release: func() error { panic(cause) }, cause: cause},
		{name: "exit", release: func() error { runtime.Goexit(); return nil }, cause: frame.ErrCallbackExited},
	} {
		t.Run(test.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				protection := &interruptedUseRelease{release: test.release}
				host, owner, use := acquireProtectedUse(t, protection)
				outcome, err := use.Close(testContext(t))
				if outcome.Released || !errors.Is(err, test.cause) {
					t.Fatalf("interrupted release lost its settlement conclusion or cause: %+v, %v", outcome, err)
				}
				testcheck.ErrorIs(t, host.Admission().RecoveryError(), framehost.ErrRecoveryRequired, "interrupted durable release left admission open")
				testcheck.Equal(t, len(protection.attempts), 1, "release retried without a caller")
				if outcome, err = use.Close(testContext(t)); err != nil || !outcome.Released || len(protection.attempts) != 2 {
					t.Fatalf("explicit close did not settle the original release: %+v, %v, calls=%d", outcome, err, len(protection.attempts))
				}
				original, retried := protection.attempts[0], protection.attempts[1]
				testcheck.Equal(t, retried.approval.ID, original.approval.ID, "retry replaced the original Use approval")
				testcheck.Equal(t, retried.proof, original.proof, "retry replaced the original release proof")
				_, err = owner.Close(testContext(t))
				testcheck.NoError(t, err)
				_, err = host.Close(testContext(t))
				testcheck.NoError(t, err)
			})
		})
	}
}

func acquireProtectedUse(t *testing.T, protection framehost.ExecutionProtection) (framehost.Host, frame.Lifetime, framehost.Use) {
	t.Helper()
	host, err := framehost.New(context.Background(), framehost.Config{Authority: protectionAuthority(protection)})
	testcheck.NoError(t, err)
	owner := frame.NewLifetime(context.Background())
	grant, err := host.Admission().OpenScope(testContext(t), "consumer")
	testcheck.NoError(t, err)
	plugin := installNative(t, host, "provider", frame.Unit{
		Declaration: frame.UnitDeclaration{ID: "main", Profile: frame.NativeGo},
		Setup:       func(context.Context, frame.Setup) ([]frame.ExportValue, error) { return nil, nil },
	})
	use, err := acquire(testContext(t), host, framehost.PlanRequest{Realm: "realm", UnitRoots: []frame.UnitRef{{InstallationID: "provider", Release: plugin.Revision(), UnitID: "main"}}}, framehost.UseConfig{Owner: owner, Scope: grant, ExecutionID: "original-execution"})
	testcheck.NoError(t, err)
	return host, owner, use
}

type gatedUseRelease struct {
	entered chan struct{}
	result  chan error
	calls   atomic.Int64
}

func TestUseSettlementRetryPreservesOriginalFailureIdentities(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		protection := &gatedUseRelease{entered: make(chan struct{}), result: make(chan error)}
		host, owner, use := acquireProtectedUse(t, protection)
		original := errors.New("original resource failure")
		settlement := errors.New("original settlement failure")
		if _, err := use.Lifetime().Own(frame.Resource{Name: "original execution", Close: func(context.Context) (frame.ReleaseState, error) {
			return frame.ResourceReleased, original
		}}); err != nil {
			t.Fatal(err)
		}
		causes := owner.ObserveCloseCauses()
		closing := owner.BeginClose(frame.ErrClosed)
		<-protection.entered
		protection.result <- settlement
		first, err := closing.Wait(t.Context())
		if first.Released || !errors.Is(err, frame.ErrUnconfirmedRelease) || !errors.Is(causes.Err(), original) || !errors.Is(causes.Err(), settlement) {
			t.Errorf("failed settlement lost original exit or failure facts: outcome=%+v error=%v causes=%v", first, err, causes.Err())
		}
		type closeResult struct {
			outcome frame.CloseOutcome
			err     error
		}
		closed := make(chan closeResult, 1)
		go func() { outcome, err := use.Close(t.Context()); closed <- closeResult{outcome, err} }()
		<-protection.entered
		protection.result <- nil
		result := <-closed
		if !result.outcome.Released || !errors.Is(result.err, original) {
			t.Errorf("retry replaced original resource failure: outcome=%+v error=%v", result.outcome, result.err)
		}
		last, err := closing.WaitReleased(t.Context())
		if !last.Released || last.ID != first.ID || !errors.Is(err, frame.ErrCloseFailed) {
			t.Errorf("retry replaced original parent close: outcome=%+v error=%v", last, err)
		}
		for _, cause := range []error{original, settlement} {
			if !errors.Is(causes.Err(), cause) || strings.Count(causes.Err().Error(), cause.Error()) != 1 {
				t.Errorf("parent lost or duplicated an original failure after retry: cause=%v report=%v", cause, causes.Err())
			}
		}
		if outcome, err := host.Close(t.Context()); !outcome.Released || !errors.Is(err, frame.ErrCloseFailed) {
			t.Errorf("Host lost its bounded close conclusion: outcome=%+v error=%v", outcome, err)
		}
	})
}

func retiredUseFailurePayload(t *testing.T) (framehost.Use, weak.Pointer[retainedPayload]) {
	t.Helper()
	protection := &interruptedUseRelease{release: func() error { return errors.New("settlement unavailable") }}
	host, owner, use := acquireProtectedUse(t, protection)
	payload := new(retainedPayload)
	original := &cleanupCause{payload: payload}
	if _, err := use.Lifetime().Own(frame.Resource{Name: "original failure payload", Close: func(context.Context) (frame.ReleaseState, error) {
		return frame.ResourceReleased, original
	}}); err != nil {
		t.Fatal(err)
	}
	if outcome, err := use.Close(testContext(t)); outcome.Released || !errors.Is(err, original) {
		t.Fatalf("failed settlement lost its original failure: outcome=%+v error=%v", outcome, err)
	}
	if outcome, err := use.Close(testContext(t)); !outcome.Released || !errors.Is(err, original) {
		t.Fatalf("retry lost its original failure: outcome=%+v error=%v", outcome, err)
	}
	if outcome, err := owner.Close(testContext(t)); !outcome.Released || !errors.Is(err, frame.ErrCloseFailed) {
		t.Fatalf("owner lost its bounded conclusion: outcome=%+v error=%v", outcome, err)
	}
	if outcome, err := host.Close(testContext(t)); !outcome.Released || !errors.Is(err, frame.ErrCloseFailed) {
		t.Fatalf("Host lost its bounded conclusion: outcome=%+v error=%v", outcome, err)
	}
	return use, weak.Make(payload)
}

func TestRetiredUseDropsOriginalFailureObservation(t *testing.T) {
	use, payload := retiredUseFailurePayload(t)
	testcheck.Collected(t, payload, "a retired Use failure")
	if outcome, err := use.Close(testContext(t)); !outcome.Released || !errors.Is(err, frame.ErrCloseFailed) {
		t.Fatalf("terminal Use lost its bounded conclusion: outcome=%+v error=%v", outcome, err)
	}
	runtime.KeepAlive(use)
}

func (*gatedUseRelease) ApproveUse(context.Context, framehost.UseApproval) (framehost.CommitState, error) {
	return framehost.Committed, nil
}

func (p *gatedUseRelease) SettleUse(context.Context, framehost.UseApproval, frame.ReleaseProof) error {
	p.calls.Add(1)
	p.entered <- struct{}{}
	return <-p.result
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
	for _, retryFails := range []bool{false, true} {
		name := "confirmed completion"
		if retryFails {
			name = "new failure"
		}
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				protection := &gatedUseRelease{entered: make(chan struct{}), result: make(chan error)}
				host, owner, use := acquireProtectedUse(t, protection)
				use.Lifetime().BeginClose(frame.ErrClosed)
				<-protection.entered
				protection.result <- errors.New("first settlement failure")
				synctest.Wait()

				var conclusion error
				if retryFails {
					conclusion = errors.New("second settlement failure")
				}
				parent, cancel := context.WithCancel(t.Context())
				cancel()
				ctx := retirementProgressContext{Context: parent, advance: sync.OnceFunc(func() {
					<-protection.entered
					protection.result <- conclusion
					synctest.Wait()
				})}
				outcome, err := use.Close(ctx)
				if outcome.Released != (conclusion == nil) || !errors.Is(err, conclusion) || errors.Is(err, context.Canceled) {
					t.Errorf("observer cancellation replaced the original conclusion: %+v, %v", outcome, err)
				}
				if retryFails {
					go func() { <-protection.entered; protection.result <- nil }()
					_, err = use.Close(t.Context())
					testcheck.NoError(t, err)
				}
				_, err = owner.Close(t.Context())
				testcheck.Check(t, err)
				_, err = host.Close(t.Context())
				testcheck.Check(t, err)
			})
		})
	}
}

func TestOverlappingUseClosesCannotPreauthorizeAnotherFailureRetry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		protection := &gatedUseRelease{entered: make(chan struct{}), result: make(chan error)}
		host, owner, use := acquireProtectedUse(t, protection)
		first, second := errors.New("first release failure"), errors.New("second release failure")
		use.Lifetime().BeginClose(frame.ErrClosed)
		<-protection.entered
		type closeResult struct {
			outcome frame.CloseOutcome
			err     error
		}
		retired := make(chan closeResult, 1)
		go func() {
			outcome, err := use.WaitRetired(t.Context())
			retired <- closeResult{outcome, err}
		}()
		synctest.Wait()
		protection.result <- first
		synctest.Wait()

		closed := make(chan closeResult, 2)
		closeUse := func(ctx context.Context) {
			outcome, err := use.Close(ctx)
			closed <- closeResult{outcome, err}
		}
		go closeUse(t.Context())
		<-protection.entered
		if observed, found := host.ObserveUse(use.ID()); !found || !errors.Is(observed.SettlementError, first) {
			t.Fatal("retry hid the outstanding settlement failure")
		}
		go closeUse(t.Context())
		// Keep a third observer from reading its conclusion until a later
		// caller has already completed the next settlement.
		resume := make(chan struct{})
		go closeUse(retirementProgressContext{Context: t.Context(), advance: func() { <-resume }})
		synctest.Wait()
		protection.result <- second
		synctest.Wait()
		if calls := protection.calls.Load(); calls != 2 {
			t.Errorf("overlapping closes authorized an unobserved failure's retry: calls=%d", calls)
		}
		if len(retired) != 0 {
			t.Fatal("full retirement completed on a failed attempt")
		}
		for range 2 {
			result := <-closed
			if result.outcome.Released || !errors.Is(result.err, second) || !errors.Is(result.err, frame.ErrUnconfirmedRelease) {
				t.Errorf("overlapping close lost the original failed attempt: %+v, %v", result.outcome, result.err)
			}
		}

		go closeUse(t.Context())
		<-protection.entered
		protection.result <- nil
		result := <-closed
		if !result.outcome.Released || result.err != nil || protection.calls.Load() != 3 {
			t.Errorf("later explicit close did not settle the original release: %+v, %v, calls=%d", result.outcome, result.err, protection.calls.Load())
		}
		if final := <-retired; !final.outcome.Released || final.outcome.ID != result.outcome.ID || final.err != nil {
			t.Errorf("retirement wait failed to span the original retries: %+v, %v", final.outcome, final.err)
		}
		close(resume)
		delayed := <-closed
		if delayed.outcome.Released || delayed.outcome.ID != result.outcome.ID || !errors.Is(delayed.err, second) {
			t.Errorf("delayed close adopted a later settlement: %+v, %v", delayed.outcome, delayed.err)
		}
		_, err := owner.Close(t.Context())
		testcheck.Check(t, err)
		_, err = host.Close(t.Context())
		testcheck.Check(t, err)
	})
}

type realmValueDriver struct {
	contract frame.Contract[string]
	bound    bool
}

func (realmValueDriver) Profile() frame.Profile { return "test.realm-value" }
func (d realmValueDriver) RealmBound() bool     { return d.bound }
func (d realmValueDriver) Prepare(_ context.Context, setup framehost.Setup) ([]frame.ExportValue, error) {
	return []frame.ExportValue{frame.Export("value", d.contract).Value(string(setup.Realm()))}, nil
}

type realmUseProtection struct{}

func (realmUseProtection) ApproveUse(context.Context, framehost.UseApproval) (framehost.CommitState, error) {
	return framehost.Committed, nil
}
func (realmUseProtection) SettleUse(context.Context, framehost.UseApproval, frame.ReleaseProof) error {
	return nil
}

type countedRealmValueDriver struct {
	realmValueDriver
	preparations atomic.Int32
}

func (d *countedRealmValueDriver) Prepare(ctx context.Context, setup framehost.Setup) ([]frame.ExportValue, error) {
	d.preparations.Add(1)
	return d.realmValueDriver.Prepare(ctx, setup)
}

func TestPendingConsumerRetainsItsOriginalProviderInstances(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		contract, err := frame.NewContract[string]("preparation.original-realm", "1")
		testcheck.NoError(t, err)
		driver := &countedRealmValueDriver{realmValueDriver: realmValueDriver{contract: contract, bound: true}}
		host := testHost(t, framehost.Config{Drivers: []framehost.Driver{driver}})
		testcheck.NoError(t, host.Register(contract))
		provider := installNative(t, host, "provider", frame.Unit{Declaration: frame.UnitDeclaration{ID: "main", Profile: driver.Profile(), Exports: []frame.ExportDeclaration{{Name: "value", Contract: contract.Ref()}}}})
		entered, release := make(chan struct{}), make(chan struct{})
		consumer := installNative(t, host, "consumer", frame.Unit{
			Declaration: frame.UnitDeclaration{ID: "main", Profile: frame.NativeGo, Imports: []frame.ImportDeclaration{{Slot: "value", Contract: contract.Ref(), Fixed: []frame.ExportRef{source("provider", provider, "main", "value", contract.Ref())}}}, Exports: []frame.ExportDeclaration{{Name: "value", Contract: contract.Ref()}}},
			Setup: func(_ context.Context, setup frame.Setup) ([]frame.ExportValue, error) {
				close(entered)
				<-release
				value, err := frame.Required("value", contract).Get(setup)
				return []frame.ExportValue{frame.Export("value", contract).Value(value)}, err
			},
		})
		root := source("consumer", consumer, "main", "value", contract.Ref())
		first, second := make(chan error, 1), make(chan error, 1)
		go func() {
			_, err := activate(t.Context(), host, framehost.PlanRequest{Realm: "realm-a", Roots: []frame.ExportRef{root}})
			first <- err
		}()
		<-entered
		go func() {
			_, err := activate(t.Context(), host, framehost.PlanRequest{Realm: "realm-b", Roots: []frame.ExportRef{root}})
			second <- err
		}()
		synctest.Wait()
		var refused error
		select {
		case refused = <-second:
		default:
			close(release)
			<-first
			<-second
			t.Fatal("another provider graph waited for the original consumer's preparation")
		}
		close(release)
		testcheck.ErrorIs(t, <-first, nil, "refused graph invalidated original preparation")
		if !errors.Is(refused, framehost.ErrInUse) || driver.preparations.Load() != 1 {
			t.Fatalf("pending consumer acquired competing provider instances: preparations=%d error=%v", driver.preparations.Load(), refused)
		}
		if _, err := activate(t.Context(), host, framehost.PlanRequest{Realm: "realm-a", Roots: []frame.ExportRef{root}}); err != nil || driver.preparations.Load() != 1 {
			t.Fatalf("original preparation was replaced: preparations=%d error=%v", driver.preparations.Load(), err)
		}
	})
}

func TestBindingPreparationRetainsExactProviderInstances(t *testing.T) {
	for _, scenario := range []struct {
		entry      string
		transitive bool
	}{
		{"activation", false},
		{"declaration", true},
		{"record", false},
		{"record", true},
	} {
		transitive, entry := scenario.transitive, scenario.entry
		t.Run(fmt.Sprintf("%s/transitive=%t", entry, transitive), func(t *testing.T) {
			ctx := testContext(t)
			contract, err := frame.NewContract[string]("binding.original-realm", "1")
			testcheck.NoError(t, err)
			driver := &countedRealmValueDriver{realmValueDriver: realmValueDriver{contract: contract, bound: true}}
			var accepted framehost.BindingSnapshot
			host := testHost(t, framehost.Config{Drivers: []framehost.Driver{driver}, ReadAcceptedBinding: func(context.Context, string, framehost.ScopeGrant) (framehost.BindingSnapshot, error) {
				return accepted.Clone(), nil
			}})
			testcheck.NoError(t, host.Register(contract))
			provider := installNative(t, host, "provider", frame.Unit{Declaration: frame.UnitDeclaration{ID: "main", Profile: driver.Profile(), Exports: []frame.ExportDeclaration{{Name: "value", Contract: contract.Ref()}}}})
			forward := func(id string, dependency frame.ExportRef) *frame.Plugin {
				return installNative(t, host, id, frame.Unit{
					Declaration: frame.UnitDeclaration{ID: "main", Profile: frame.NativeGo, Imports: []frame.ImportDeclaration{{Slot: "value", Contract: contract.Ref(), Fixed: []frame.ExportRef{dependency}}}, Exports: []frame.ExportDeclaration{{Name: "value", Contract: contract.Ref()}}},
					Setup: func(_ context.Context, setup frame.Setup) ([]frame.ExportValue, error) {
						value, err := frame.Required("value", contract).Get(setup)
						return []frame.ExportValue{frame.Export("value", contract).Value(value)}, err
					},
				})
			}
			dependency := source("provider", provider, "main", "value", contract.Ref())
			if transitive {
				middle := forward("middle", dependency)
				dependency = source("middle", middle, "main", "value", contract.Ref())
			}
			consumer := forward("consumer", dependency)
			root := source("consumer", consumer, "main", "value", contract.Ref())
			prepared, err := activate(ctx, host, framehost.PlanRequest{Realm: "realm-a", Roots: []frame.ExportRef{root}})
			testcheck.NoError(t, err)
			accepted, err = prepared.Snapshot()
			testcheck.NoError(t, err)
			owner, scope := ownerAndScope(t, host)
			original, err := host.Acquire(ctx, prepared, framehost.UseConfig{Owner: owner, Scope: scope})
			testcheck.NoError(t, err)
			defer original.Close(context.Background())
			originals := make(map[string]bool)
			for _, observation := range host.Observations() {
				originals[observation.ID] = true
			}
			config := framehost.UseConfig{Owner: owner, Scope: scope}
			switch entry {
			case "activation":
				_, err = activate(ctx, host, framehost.PlanRequest{Realm: "realm-b", Roots: []frame.ExportRef{root}})
			case "declaration":
				var use framehost.Use
				use, err = acquire(ctx, host, framehost.PlanRequest{Realm: "realm-b", UnitRoots: []frame.UnitRef{root.UnitRef}}, config)
				if use.Valid() {
					_, _ = use.Close(ctx)
				}
			case "record":
				var use framehost.Use
				use, err = host.AcquireRecord(ctx, "realm-b", "original-record", config)
				if use.Valid() {
					_, _ = use.Close(ctx)
				}
			}
			if !errors.Is(err, framehost.ErrInUse) || driver.preparations.Load() != 1 {
				t.Fatalf("another physical provider graph reused the original consumer: preparations=%d error=%v", driver.preparations.Load(), err)
			}
			for _, observation := range host.Observations() {
				if !originals[observation.ID] {
					testcheck.ErrorIs(t, host.WaitInstanceRetired(ctx, observation.ID), nil, "refused graph stranded an unstarted instance")
				}
			}
			testcheck.ErrorIs(t, framehost.BorrowExport(ctx, original, root, func(_ context.Context, value string) error {
				if value != "realm-a" {
					t.Errorf("refused graph rewrote the original provider: %q", value)
				}
				return nil
			}), nil, "refused graph invalidated an accepted borrow")
			testcheck.ErrorIs(t, host.Admission().RecoveryError(), nil, "binding refusal fenced unrelated work")
			testcheck.NoError(t, host.Retire(ctx, "consumer"))
			if outcome, err := original.Close(ctx); !outcome.Released || err != nil {
				t.Fatalf("original borrow did not retire: %+v, %v", outcome, err)
			}
			testcheck.NoError(t, host.WaitRetired(ctx, "consumer"))
			if transitive {
				testcheck.NoError(t, host.Retire(ctx, "middle"))
				testcheck.NoError(t, host.WaitRetired(ctx, "middle"))
			}
			next, err := host.AcquireRecord(ctx, "realm-b", "original-record", config)
			testcheck.ErrorIs(t, err, nil, "original retirement did not admit a fresh realization")
			defer next.Close(context.Background())
			if err := framehost.BorrowExport(ctx, next, root, func(_ context.Context, value string) error {
				if value != "realm-b" {
					t.Errorf("fresh preparation adopted an old realm: %q", value)
				}
				return nil
			}); err != nil || driver.preparations.Load() != 2 {
				t.Fatalf("fresh graph did not own its original provider: preparations=%d error=%v", driver.preparations.Load(), err)
			}
		})
	}
}

func TestExactRootUsesItsDriverRealmWhenOtherRealmsAreReady(t *testing.T) {
	for _, mode := range []frame.ContractMode{frame.NativeMode, frame.PortableMode} {
		for _, bound := range []bool{true, false} {
			name := "shared execution"
			if bound {
				name = "realm-bound execution"
			}
			t.Run(string(mode)+"/"+name, func(t *testing.T) {
				ctx := testContext(t)
				descriptor := []byte(`{"protocol":"realm-value-test"}`)
				contract, err := frame.NewContract[string]("test.realm-value", "1")
				if mode == frame.PortableMode {
					contract, err = frame.BindContract[string](frame.ContractRef{Name: "test.realm-value", Version: "1", Kind: frame.ServiceKind, Mode: mode, Digest: value.Hash(descriptor)}, descriptor)
				}
				testcheck.NoError(t, err)
				driver := realmValueDriver{contract: contract, bound: bound}
				var accepted framehost.BindingSnapshot
				host := testHost(t, framehost.Config{Drivers: []framehost.Driver{driver}, ReadAcceptedBinding: func(context.Context, string, framehost.ScopeGrant) (framehost.BindingSnapshot, error) {
					return accepted.Clone(), nil
				}})
				testcheck.NoError(t, host.Register(contract))
				plugin, err := frame.Define(frame.Definition{Revision: value.Hash([]byte("realm-value-test")), Units: []frame.Unit{{Declaration: frame.UnitDeclaration{ID: "value", Profile: driver.Profile(), Exports: []frame.ExportDeclaration{{Name: "value", Contract: contract.Ref()}}}}}})
				testcheck.NoError(t, err)
				_, err = host.Install(ctx, framehost.InstallationConfig{ID: "provider", Plugin: plugin, Enabled: true})
				testcheck.NoError(t, err)
				root := source("provider", plugin, "value", "value", contract.Ref())
				owner, scope := ownerAndScope(t, host)
				activate := func(realm framehost.RealmID) string {
					t.Helper()
					plan, err := activate(ctx, host, framehost.PlanRequest{Realm: realm, Roots: []frame.ExportRef{root}})
					testcheck.NoError(t, err)
					id, err := plan.RootInstance()
					testcheck.NoError(t, err)
					return id
				}
				first, second := activate("realm-a"), activate("realm-b")
				for _, realm := range []framehost.RealmID{"realm-a", "realm-b"} {
					plan, err := host.Plan(ctx, framehost.PlanRequest{Realm: realm, Roots: []frame.ExportRef{root}})
					testcheck.NoError(t, err)
					accepted, err = plan.Snapshot()
					testcheck.NoError(t, err)
					for _, restore := range []bool{false, true} {
						var use framehost.Use
						config := framehost.UseConfig{Owner: owner, Scope: scope}
						if restore {
							use, err = host.AcquireRecord(ctx, realm, "accepted-record", config)
						} else {
							use, err = host.Acquire(ctx, plan, config)
						}
						if err != nil {
							t.Fatalf("acquire %s: %v", realm, err)
						}
						testcheck.NoError(t, framehost.BorrowExport(ctx, use, root, func(_ context.Context, actual string) error {
							var expected string
							if bound {
								expected = string(realm)
							}
							if actual != expected {
								t.Errorf("borrowed another execution's root: got %q, want %q", actual, expected)
							}
							return nil
						}))
						if outcome, err := use.Close(ctx); err != nil || !outcome.Released {
							t.Fatalf("close: %+v, %v", outcome, err)
						}
					}
				}
				testcheck.NoError(t, host.RetireInstance(ctx, first))
				testcheck.NoError(t, host.WaitInstanceRetired(ctx, first))
				if same := activate("realm-b") == second; same != bound {
					t.Fatalf("retirement crossed execution identity: realm-bound=%v same=%v", bound, same)
				}
			})
		}
	}
}

func TestAcquireChildInheritsTheOriginalExecution(t *testing.T) {
	for _, bound := range []bool{false, true} {
		name := "shared execution"
		if bound {
			name = "realm-bound execution"
		}
		t.Run(name, func(t *testing.T) {
			contract, err := frame.NewContract[string]("example.inherited-realm", "1")
			testcheck.NoError(t, err)
			driver := realmValueDriver{contract: contract, bound: bound}
			host := testHost(t, framehost.Config{Drivers: []framehost.Driver{driver}, Authority: protectionAuthority(realmUseProtection{})})
			testcheck.NoError(t, host.Register(contract))
			plugin := installNative(t, host, "provider", frame.Unit{Declaration: frame.UnitDeclaration{ID: "main", Profile: driver.Profile(), Exports: []frame.ExportDeclaration{{Name: "value", Contract: contract.Ref()}}}})
			root := frame.UnitRef{InstallationID: "provider", Release: plugin.Revision(), UnitID: "main"}
			owner, scope := ownerAndScope(t, host)
			parent, err := acquire(t.Context(), host, framehost.PlanRequest{Realm: "original-realm", UnitRoots: []frame.UnitRef{root}}, framehost.UseConfig{Owner: owner, Scope: scope, ExecutionID: "original-execution"})
			testcheck.NoError(t, err)
			plan, err := host.Plan(t.Context(), framehost.PlanRequest{Realm: parent.Realm(), UnitRoots: []frame.UnitRef{root}})
			testcheck.NoError(t, err)
			child, err := host.AcquireChild(t.Context(), parent, plan)
			testcheck.NoError(t, err)
			grandchild, err := host.AcquireChild(t.Context(), child, plan)
			testcheck.NoError(t, err)
			if child.Realm() != parent.Realm() || grandchild.Realm() != parent.Realm() {
				t.Fatal("a descendant changed its original realm")
			}
			if binding := grandchild.Binding(); len(binding.UnitRoots) != 1 || binding.UnitRoots[0] != root || len(host.Observations()) != 1 {
				t.Fatalf("descendant prepared another unit or execution: %+v", binding)
			}
			other, err := host.Plan(t.Context(), framehost.PlanRequest{Realm: "other-realm", UnitRoots: []frame.UnitRef{root}})
			testcheck.NoError(t, err)
			if use, err := host.AcquireChild(t.Context(), parent, other); use.Valid() || !errors.Is(err, frame.ErrContractMismatch) {
				t.Fatalf("child acquired a plan for another realm: %v, %v", use, err)
			}
			_, err = child.Close(testContext(t))
			testcheck.NoError(t, err)
			_, err = parent.Close(t.Context())
			testcheck.NoError(t, err)
			if use, err := host.AcquireChild(t.Context(), parent, plan); use.Valid() || !errors.Is(err, frame.ErrClosed) {
				t.Fatalf("closed parent admitted another descendant: %v, %v", use, err)
			}
			if use, err := acquire(t.Context(), host, unitRoot(root), framehost.UseConfig{}); use.Valid() || !errors.Is(err, frame.ErrInvalid) {
				t.Fatalf("missing owner was not refused at the boundary: %v, %v", use, err)
			}
		})
	}
}
