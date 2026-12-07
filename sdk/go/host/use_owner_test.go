package host_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	"github.com/Tangerg/frame/sdk/go/value"
)

func TestUseOwnershipCycleIsRefusedBeforePreparation(t *testing.T) {
	ctx := testContext(t)
	host := testHost(t, framehost.Config{})
	service, err := framehost.NewContract[string]("owner.preparation", "1")
	testcheck.NoError(t, err)
	testcheck.NoError(t, host.Register(service))
	var providerOwner frame.Lifetime
	provider := installNative(t, host, "provider", framehost.Unit{
		Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo, Exports: []framehost.ExportDeclaration{{Name: "service", Contract: service.Ref()}}},
		Setup: func(_ context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
			providerOwner = setup.Lifetime()
			return []framehost.ExportValue{framehost.Export("service", service).Value("original")}, nil
		},
	})
	providerSource := source("provider", provider, "main", "service", service.Ref())
	_, err = host.Activate(ctx, providerSource)
	testcheck.NoError(t, err)
	var preparations atomic.Int32
	consumer := installNative(t, host, "consumer", framehost.Unit{
		Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo, Imports: []framehost.ImportDeclaration{{Slot: "service", Contract: service.Ref(), Fixed: []framehost.ExportRef{providerSource}}}},
		Setup: func(context.Context, framehost.Setup) ([]framehost.ExportValue, error) {
			preparations.Add(1)
			return nil, nil
		},
	})
	root := framehost.UnitRef{InstallationID: "consumer", Release: consumer.Revision(), UnitID: "main"}
	owner, scope := ownerAndScope(t, host)
	use, err := host.AcquireUnit(ctx, "", root, framehost.UseConfig{Owner: providerOwner, Scope: scope})
	if use.Valid() || !errors.Is(err, framehost.ErrDependencyCycle) {
		t.Fatalf("invalid ownership was not refused: valid=%v, error=%v", use.Valid(), err)
	}
	if preparations.Load() != 0 {
		t.Fatalf("refused ownership executed consumer preparation %d times", preparations.Load())
	}
	testcheck.NoError(t, host.WaitRetired(ctx, "consumer"))
	accepted, err := host.AcquireUnit(ctx, "", root, framehost.UseConfig{Owner: owner, Scope: scope})
	if err != nil {
		t.Fatalf("refused preparation retained its original binding: %v", err)
	}
	if preparations.Load() != 1 {
		t.Errorf("valid ownership did not prepare exactly once: %d", preparations.Load())
	}
	if outcome, err := accepted.Close(ctx); !outcome.Released || err != nil {
		t.Fatalf("valid borrow did not retire: %+v, %v", outcome, err)
	}
}

func TestUseOwnershipIsRecheckedAfterPreparation(t *testing.T) {
	ctx := testContext(t)
	host := testHost(t, framehost.Config{})
	var originalOwner frame.Lifetime
	ownerPlugin := installNative(t, host, "owner", framehost.Unit{
		Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo},
		Setup: func(_ context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
			originalOwner = setup.Lifetime()
			return nil, nil
		},
	})
	ownerRoot := framehost.UnitRef{InstallationID: "owner", Release: ownerPlugin.Revision(), UnitID: "main"}
	_, err := host.ActivateUnit(ctx, "", ownerRoot)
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
	consumer := installNative(t, host, "consumer", framehost.Unit{
		Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo},
		Setup: func(ctx context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
			var err error
			reverse, err = host.AcquireUnit(ctx, "", ownerRoot, framehost.UseConfig{Owner: setup.Lifetime(), Scope: scope})
			return nil, err
		},
	})
	root := framehost.UnitRef{InstallationID: "consumer", Release: consumer.Revision(), UnitID: "main"}
	use, err := host.AcquireUnit(ctx, "", root, framehost.UseConfig{Owner: originalOwner, Scope: scope})
	if use.Valid() || !errors.Is(err, framehost.ErrDependencyCycle) {
		t.Fatalf("preparation introduced an accepted ownership cycle: valid=%v, error=%v", use.Valid(), err)
	}
	if !reverse.Valid() {
		t.Fatal("preparation did not create its original reverse ownership")
	}
	if err := host.ValidateUse(ctx, reverse); err != nil {
		t.Fatalf("refused handoff rewrote another accepted borrow: %v", err)
	}
	if err := host.Admission().RecoveryError(); err != nil {
		t.Fatalf("refused cyclic ownership fenced unrelated work: %v", err)
	}
}

type retirementReentryError struct {
	use     framehost.Use
	once    sync.Once
	reenter func()
}

func (e *retirementReentryError) Error() string {
	if outcome, closing := e.use.Lifetime().CloseOutcome(); closing && outcome.Released {
		e.once.Do(e.reenter)
	}
	return "original cleanup diagnostic"
}

func TestReleasedUseDropsOriginalEdgesBeforeForwardingDiagnostics(t *testing.T) {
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
	plugin := installNative(t, host, "owners", framehost.Unit{
		Declaration: framehost.UnitDeclaration{ID: "left", Profile: framehost.NativeGo},
		Setup: func(_ context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
			left = setup.Lifetime()
			return nil, nil
		},
	}, framehost.Unit{
		Declaration: framehost.UnitDeclaration{ID: "right", Profile: framehost.NativeGo},
		Setup: func(_ context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
			right = setup.Lifetime()
			return nil, nil
		},
	})
	leftRoot := framehost.UnitRef{InstallationID: "owners", Release: plugin.Revision(), UnitID: "left"}
	rightRoot := framehost.UnitRef{InstallationID: "owners", Release: plugin.Revision(), UnitID: "right"}
	for _, root := range []framehost.UnitRef{leftRoot, rightRoot} {
		_, err := host.ActivateUnit(ctx, "", root)
		testcheck.NoError(t, err)
	}
	scope, err := host.Admission().OpenScope(ctx, "borrow")
	testcheck.NoError(t, err)
	use, err := host.AcquireUnit(ctx, "", rightRoot, framehost.UseConfig{Owner: left, Scope: scope})
	testcheck.NoError(t, err)
	var acquireErr error
	cause := &retirementReentryError{use: use, reenter: func() {
		reverse, acquireErr = host.AcquireUnit(ctx, "", leftRoot, framehost.UseConfig{Owner: right, Scope: scope})
	}}
	if _, err := use.Lifetime().Own(frame.Resource{Name: "diagnostic", Close: func(context.Context) (frame.ReleaseState, error) {
		return frame.ResourceReleased, cause
	}}); err != nil {
		t.Fatal(err)
	}
	if outcome, err := use.Close(ctx); !outcome.Released || !errors.Is(err, frame.ErrCloseFailed) {
		t.Fatalf("original Use close: %+v, %v", outcome, err)
	}
	if !reverse.Valid() || acquireErr != nil {
		t.Fatalf("released edge still governed diagnostic reentry: %v", acquireErr)
	}
}

func TestDynamicUseCyclesAreRejectedWithoutRetainingInstances(t *testing.T) {
	for _, size := range []int{2, 3} {
		t.Run(fmt.Sprintf("%d-owners", size), func(t *testing.T) {
			ctx := testContext(t)
			host := testHost(t, framehost.Config{})
			owners := make([]frame.Lifetime, size)
			roots := make([]framehost.UnitRef, size)
			for index := range size {
				id := framehost.InstallationID(fmt.Sprintf("owner-%d", index))
				plugin := installNative(t, host, string(id), framehost.Unit{
					Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo},
					Setup: func(_ context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
						owners[index] = setup.Lifetime()
						return nil, nil
					},
				})
				roots[index] = framehost.UnitRef{InstallationID: id, Release: plugin.Revision(), UnitID: "main"}
				_, err := host.ActivateUnit(ctx, "", roots[index])
				testcheck.NoError(t, err)
			}
			_, scope := ownerAndScope(t, host)
			for index := range size - 1 {
				if _, err := host.AcquireUnit(ctx, "", roots[index+1], framehost.UseConfig{Owner: owners[index], Scope: scope}); err != nil {
					t.Fatalf("acyclic ownership refused: %v", err)
				}
			}
			use, err := host.AcquireUnit(ctx, "", roots[0], framehost.UseConfig{Owner: owners[size-1], Scope: scope})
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
	service, err := framehost.NewContract[string]("owner.provider", "1")
	testcheck.NoError(t, err)
	testcheck.NoError(t, host.Register(service))
	setups := make(map[framehost.UnitID]framehost.Setup)
	prepare := func(_ context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
		setups[setup.Unit().ID] = setup
		if setup.Unit().ID == "provider" {
			return []framehost.ExportValue{framehost.Export("service", service).Value("value")}, nil
		}
		return nil, nil
	}
	provider := installNative(t, host, "provider", framehost.Unit{
		Declaration: framehost.UnitDeclaration{ID: "provider", Profile: framehost.NativeGo, Exports: []framehost.ExportDeclaration{{Name: "service", Contract: service.Ref()}}}, Setup: prepare,
	})
	providerSource := source("provider", provider, "provider", "service", service.Ref())
	consumer := installNative(t, host, "consumer", framehost.Unit{
		Declaration: framehost.UnitDeclaration{ID: "consumer", Profile: framehost.NativeGo, Imports: []framehost.ImportDeclaration{{Slot: "service", Contract: service.Ref(), Fixed: []framehost.ExportRef{providerSource}}}}, Setup: prepare,
	})
	independent := installNative(t, host, "independent", framehost.Unit{
		Declaration: framehost.UnitDeclaration{ID: "independent", Profile: framehost.NativeGo}, Setup: prepare,
	})
	refs := map[framehost.UnitID]framehost.UnitRef{
		"provider":    providerSource.UnitRef,
		"consumer":    {InstallationID: "consumer", Release: consumer.Revision(), UnitID: "consumer"},
		"independent": {InstallationID: "independent", Release: independent.Revision(), UnitID: "independent"},
	}
	for _, id := range []framehost.UnitID{"consumer", "independent"} {
		_, err := host.ActivateUnit(ctx, "", refs[id])
		testcheck.NoError(t, err)
	}
	owner, scope := ownerAndScope(t, host)
	acquire := func(id framehost.UnitID, config framehost.UseConfig) (framehost.Use, error) {
		t.Helper()
		plan, err := host.PlanUnit(ctx, "", refs[id], nil)
		testcheck.NoError(t, err)
		return host.Acquire(ctx, plan, config)
	}
	for _, id := range []framehost.UnitID{"provider", "consumer"} {
		if use, err := acquire(id, framehost.UseConfig{Owner: setups["provider"].Lifetime(), Scope: scope}); !errors.Is(err, framehost.ErrDependencyCycle) || use.Valid() {
			t.Fatalf("owner cycle accepted for %s: use=%v error=%v", id, use, err)
		}
	}
	parent, err := acquire("independent", framehost.UseConfig{Owner: setups["provider"].Lifetime(), Scope: scope})
	testcheck.NoError(t, err)
	plan, err := host.PlanUnit(ctx, parent.Realm(), refs["consumer"], nil)
	testcheck.NoError(t, err)
	if use, err := host.AcquireChild(ctx, parent, plan); !errors.Is(err, framehost.ErrDependencyCycle) || use.Valid() {
		t.Fatalf("nested owner cycle accepted: use=%v error=%v", use, err)
	}
	_, err = parent.Close(ctx)
	testcheck.NoError(t, err)
	for _, actualOwner := range []frame.Lifetime{owner, setups["consumer"].Lifetime()} {
		use, err := acquire("provider", framehost.UseConfig{Owner: actualOwner, Scope: scope})
		if err != nil {
			t.Fatalf("acyclic consumer ownership rejected: %v", err)
		}
		_, err = use.Close(ctx)
		testcheck.NoError(t, err)
	}
	for _, id := range []framehost.UnitID{"consumer", "provider", "independent"} {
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
	var setup framehost.Setup
	firstPlugin := installNative(t, first, "first", framehost.Unit{
		Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo},
		Setup: func(_ context.Context, original framehost.Setup) ([]framehost.ExportValue, error) {
			setup = original
			return nil, nil
		},
	})
	secondPlugin := installNative(t, second, "second", framehost.Unit{
		Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo},
		Setup:       func(context.Context, framehost.Setup) ([]framehost.ExportValue, error) { return nil, nil },
	})
	firstRoot := framehost.UnitRef{InstallationID: "first", Release: firstPlugin.Revision(), UnitID: "main"}
	secondRoot := framehost.UnitRef{InstallationID: "second", Release: secondPlugin.Revision(), UnitID: "main"}
	owner, firstScope := ownerAndScope(t, first)
	_, secondScope := ownerAndScope(t, second)
	firstUse, err := first.AcquireUnit(ctx, "", firstRoot, framehost.UseConfig{Owner: owner, Scope: firstScope})
	testcheck.NoError(t, err)
	secondUse, err := second.AcquireUnit(ctx, "", secondRoot, framehost.UseConfig{Owner: owner, Scope: secondScope})
	if err != nil {
		t.Fatalf("external owner could not compose independent Hosts: %v", err)
	}
	for _, foreign := range []frame.Lifetime{setup.Lifetime(), firstUse.Lifetime()} {
		use, err := second.AcquireUnit(ctx, "", secondRoot, framehost.UseConfig{Owner: foreign, Scope: secondScope})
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
	plugin := installNative(t, host, "owner", framehost.Unit{
		Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo},
		Setup: func(_ context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
			lifetime = setup.Lifetime()
			return nil, nil
		},
	})
	_, err := host.ActivateUnit(ctx, "", framehost.UnitRef{InstallationID: "owner", Release: plugin.Revision(), UnitID: "main"})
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
	original := framehost.UseOwner{ID: "consumer.documents", Held: func(context.Context, framehost.InstallationID) ([]value.Digest, error) {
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
		{OwnerID: "owner-a", Dependency: framehost.ReleaseRef{InstallationID: "installation", Release: value.Hash([]byte("a"))}},
		{OwnerID: "owner-z", Dependency: framehost.ReleaseRef{InstallationID: "installation", Release: value.Hash([]byte("z"))}},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("retained = %+v, want %+v", got, want)
	}
}
