package host

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

func TestPreparedBindingCannotAdoptSuccessorInstances(t *testing.T) {
	for _, scenario := range []struct {
		name        string
		unitRoot    bool
		changed     InstallationID
		recordID    string
		sameBinding bool
	}{
		{"export/root/plan", false, "root", "", false},
		{"export/root/record", false, "root", "original-binding", false},
		{"export/dependency/plan", false, "dependency", "", false},
		{"export/dependency/record", false, "dependency", "original-binding", false},
		{"unit/root/plan", true, "root", "", false},
		{"unit/root/record", true, "root", "original-binding", false},
		{"unit/dependency/plan", true, "dependency", "", false},
		{"unit/dependency/record", true, "dependency", "original-binding", false},
		{"same graph/export/root/plan", false, "root", "", true},
		{"same graph/export/root/record", false, "root", "original-binding", true},
		{"same graph/export/dependency/plan", false, "dependency", "", true},
		{"same graph/export/dependency/record", false, "dependency", "original-binding", true},
		{"same graph/unit/root/plan", true, "root", "", true},
		{"same graph/unit/root/record", true, "root", "original-binding", true},
		{"same graph/unit/dependency/plan", true, "dependency", "", true},
		{"same graph/unit/dependency/record", true, "dependency", "original-binding", true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			var accepted BindingSnapshot
			host, err := New(context.Background(), Config{ReadAcceptedBinding: func(context.Context, string, ScopeGrant) (BindingSnapshot, error) {
				return accepted.Clone(), nil
			}})
			testcheck.NoError(t, err)
			owner := frame.NewLifetime(context.Background())
			t.Cleanup(func() {
				cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				if outcome, err := owner.Close(cleanup); err != nil || !outcome.Released {
					t.Errorf("owner close: %+v, %v", outcome, err)
				}
				if outcome, err := host.Close(cleanup); err != nil || !outcome.Released {
					t.Errorf("host close: %+v, %v", outcome, err)
				}
			})
			scope, err := host.Admission().OpenScope(ctx, "identity-consumer")
			testcheck.NoError(t, err)
			input, err := NewContract[string]("test.identity-input", "1")
			testcheck.NoError(t, err)
			output, err := NewContract[string]("test.identity-output", "1")
			testcheck.NoError(t, err)
			testcheck.NoError(t, host.Register(input, output))
			dependency, err := Define(Definition{Revision: framevalue.Hash([]byte("identity-dependency")), Units: []Unit{{
				Declaration: UnitDeclaration{ID: "provider", Profile: NativeGo, Exports: []ExportDeclaration{{Name: "value", Contract: input.Ref()}}},
				Setup: func(_ context.Context, setup Setup) ([]ExportValue, error) {
					return []ExportValue{Export("value", input).Value(string(setup.Configuration()))}, nil
				},
			}}})
			testcheck.NoError(t, err)
			rootPlugin, err := Define(Definition{Revision: framevalue.Hash([]byte("identity-root")), Units: []Unit{{
				Declaration: UnitDeclaration{ID: "consumer", Profile: NativeGo, Imports: []ImportDeclaration{{Slot: "input", Contract: input.Ref()}}, Exports: []ExportDeclaration{{Name: "value", Contract: output.Ref()}}},
				Setup: func(_ context.Context, setup Setup) ([]ExportValue, error) {
					provider, err := Required("input", input).Get(setup)
					if err != nil {
						return nil, err
					}
					return []ExportValue{Export("value", output).Value(string(setup.Configuration()) + "/" + provider)}, nil
				},
			}}})
			testcheck.NoError(t, err)
			for _, config := range []InstallationConfig{{ID: "dependency", Plugin: dependency, Configuration: []byte("before"), Enabled: true}, {ID: "root", Plugin: rootPlugin, Configuration: []byte("before"), Enabled: true}} {
				_, err := host.Install(ctx, config)
				testcheck.NoError(t, err)
			}
			root := ExportRef{InstallationID: "root", Release: rootPlugin.Revision(), UnitID: "consumer", Export: "value", Contract: output.Ref()}
			activateRoot := func() (BindingPlan, error) {
				if scenario.unitRoot {
					return host.ActivateUnit(ctx, "", root.UnitRef)
				}
				return host.Activate(ctx, root)
			}
			prepared, err := activateRoot()
			testcheck.NoError(t, err)
			accepted, err = prepared.Snapshot()
			testcheck.NoError(t, err)
			original := accepted.Clone()
			plugin := rootPlugin
			if scenario.changed == "dependency" {
				plugin = dependency
			}
			// The two existing acquisition stages provide a deterministic pause
			// without adding a production hook or relying on scheduler timing.
			if !scenario.sameBinding {
				testcheck.NoError(t, host.Replace(ctx, scenario.changed, plugin, []byte("after")))
			}
			for _, installation := range []InstallationID{"root", scenario.changed} {
				testcheck.NoError(t, host.Retire(ctx, installation))
				testcheck.NoError(t, host.WaitRetired(ctx, installation))
			}
			replacement, err := activateRoot()
			testcheck.NoError(t, err)
			fresh, err := replacement.Snapshot()
			testcheck.NoError(t, err)
			firstID, err := prepared.RootInstance()
			testcheck.NoError(t, err)
			nextID, err := replacement.RootInstance()
			if err != nil || firstID == nextID {
				t.Fatalf("successor reused execution identity: %s, %v", nextID, err)
			}
			if same, err := original.sameIdentity(fresh); err != nil || same != scenario.sameBinding {
				t.Fatalf("replacement setup identity differs from its configuration: same=%t error=%v", same, err)
			}
			config := UseConfig{Owner: owner, Scope: scope}
			var use Use
			if scenario.recordID != "" {
				use, err = host.acquirePrepared(ctx, prepared.plan.(*capturedPlan), useRequest{UseConfig: config}, scenario.recordID)
			} else {
				use, err = host.Acquire(ctx, prepared, config)
			}
			if !errors.Is(err, ErrStaleBinding) || use.Valid() {
				if use.Valid() {
					_, _ = use.Close(ctx)
				}
				t.Fatalf("old binding acquired another setup: use=%v, err=%v", use.Valid(), err)
			}
			accepted = fresh
			if scenario.recordID != "" {
				use, err = host.AcquireRecord(ctx, "", scenario.recordID, config)
			} else {
				use, err = host.Acquire(ctx, replacement, config)
			}
			if err != nil {
				t.Fatalf("current setup was refused: %v", err)
			}
			if outcome, err := use.Close(ctx); err != nil || !outcome.Released {
				t.Fatalf("current use close: %+v, %v", outcome, err)
			}
		})
	}
}

func TestCapturedPlanRejectsLostAuthorityBeforePublicationWithdrawal(t *testing.T) {
	for _, scenario := range []struct {
		name   string
		revoke func(Host, ScopeGrant, *unitInstance)
		want   error
	}{
		{"start grant before lifetime cancellation", func(host Host, grant ScopeGrant, _ *unitInstance) { host.Admission().FenceScope(grant.ID()) }, ErrFenced},
		{"start grant after lifetime cancellation", func(host Host, grant ScopeGrant, instance *unitInstance) {
			host.Admission().FenceScope(grant.ID())
			instance.lifetime.Cancel(ErrFenced)
		}, ErrStaleBinding},
		{"instance lifetime", func(_ Host, _ ScopeGrant, instance *unitInstance) { instance.lifetime.BeginClose(frame.ErrClosed) }, ErrStaleBinding},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			host, err := New(ctx, Config{})
			testcheck.NoError(t, err)
			defer func() {
				if outcome, err := host.Close(ctx); err != nil || !outcome.Released {
					t.Errorf("host close: %+v, %v", outcome, err)
				}
			}()
			point, err := NewPoint[string, string]("selection.point", "1")
			testcheck.NoError(t, err)
			testcheck.NoError(t, host.Register(point))
			plugin, err := Define(Definition{Revision: framevalue.Hash([]byte("selection-authority")), Units: []Unit{{
				Declaration: UnitDeclaration{ID: "main", Profile: NativeGo, Exports: []ExportDeclaration{{Name: "member", Contract: point.Ref()}}},
				Setup: func(context.Context, Setup) ([]ExportValue, error) {
					return []ExportValue{Offer("member", point).Value("metadata", "value")}, nil
				},
			}}})
			testcheck.NoError(t, err)
			_, err = host.Install(ctx, InstallationConfig{ID: "publisher", Plugin: plugin, Enabled: true})
			testcheck.NoError(t, err)
			grant, err := host.Admission().OpenScope(ctx, "publisher.start")
			testcheck.NoError(t, err)
			running, err := host.StartUnit(ctx, grant, UnitRef{InstallationID: "publisher", Release: plugin.Revision(), UnitID: "main"})
			testcheck.NoError(t, err)
			snapshot, err := host.Snapshot(ctx, point.Ref())
			testcheck.NoError(t, err)
			candidates, err := Candidates(snapshot, point)
			testcheck.NoError(t, err)
			selection, err := Select(snapshot, point, "selection", candidates...)
			testcheck.NoError(t, err)
			plan, err := Capture(snapshot, selection.Ref())
			testcheck.NoError(t, err)
			// The observer cancels before acquiring Host.mu for withdrawal. Stop it
			// before revocation so both sides of that cancellation are deterministic.
			host.mu.Lock()
			instance := host.allInstances[running.ID()]
			for _, stop := range instance.stops {
				if !stop() {
					host.mu.Unlock()
					t.Fatal("authority observer ran before the controlled revocation")
				}
			}
			scenario.revoke(host, grant, instance)
			err = host.validatePlanLocked(plan.plan)
			host.mu.Unlock()
			if !errors.Is(err, scenario.want) {
				t.Fatalf("captured plan rejection = %v, want %v", err, scenario.want)
			}
		})
	}
}

func TestUseEnterRejectsUnissuedUse(t *testing.T) {
	for _, use := range []Use{{}} {
		if work, err := use.Enter(t.Context()); !errors.Is(err, frame.ErrInvalid) || work.Valid() {
			t.Fatalf("unissued use accepted work: %v, %v", work, err)
		}
	}
}

func TestRestoredScopeAdvancesOnlyOriginalAdmittedRevision(t *testing.T) {
	for _, laterFence := range []bool{false, true} {
		name := "original transition"
		if laterFence {
			name = "later fence"
		}
		t.Run(name, func(t *testing.T) {
			admission := NewAdmission()
			key := installationScope("provider")
			original, err := admission.openScope(key)
			testcheck.NoError(t, err)
			admission.fenceScope(key)
			admitted := admission.captureScope(key)
			if laterFence {
				admission.fenceScope(key)
			}
			restored, err := admission.restoreScope(key, admitted)
			testcheck.NoError(t, err)
			testcheck.ErrorIs(t, admission.ValidateScope(original), ErrFenced, "restoration revived an old grant")
			if laterFence {
				if err := admission.ValidateScope(restored); !errors.Is(err, ErrFenced) || restored.Generation() != original.Generation() {
					t.Fatalf("restoration erased a later fence: generation=%d error=%v", restored.Generation(), err)
				}
			} else if err := admission.ValidateScope(restored); err != nil || restored.Generation() != original.Generation()+1 {
				t.Fatalf("committed transition did not receive its new authority: generation=%d error=%v", restored.Generation(), err)
			}
			replayed, err := admission.restoreScope(key, admitted)
			if err != nil || replayed != restored {
				t.Fatalf("replaying original transition advanced authority twice: %+v, %v", replayed, err)
			}
		})
	}
}

func TestSetupPublicationAndReadinessCommitTogether(t *testing.T) {
	host, err := New(t.Context(), Config{})
	testcheck.NoError(t, err)
	defer host.Close(context.Background())
	contract, err := NewContract[string]("preparation.atomic", "1")
	testcheck.NoError(t, err)
	testcheck.NoError(t, host.Register(contract))
	plugin, err := Define(Definition{Revision: framevalue.Hash([]byte("preparation atomic")), Units: []Unit{{
		Declaration: UnitDeclaration{ID: "main", Profile: NativeGo, Exports: []ExportDeclaration{{Name: "value", Contract: contract.Ref()}}},
		Setup:       func(context.Context, Setup) ([]ExportValue, error) { return nil, nil },
	}}})
	testcheck.NoError(t, err)
	record, err := host.Install(t.Context(), InstallationConfig{ID: "publisher", Plugin: plugin, Enabled: true})
	testcheck.NoError(t, err)
	source := ExportRef{InstallationID: record.ID, Release: record.Release, UnitID: "main", Export: "value", Contract: contract.Ref()}
	plan, err := host.Plan(t.Context(), source)
	testcheck.NoError(t, err)
	declared := plan.plan.(*declaredPlan)
	host.mu.Lock()
	preparation := &bindingPreparation{host: host.hostState, binding: declared.binding}
	instance, _, err := preparation.planInstanceLocked(declared.binding.Units[0], declared.reads, preparationScope{})
	host.mu.Unlock()
	testcheck.NoError(t, err)
	prepared, err := host.prepareSetupExports(t.Context(), instance, []ExportValue{Export("value", contract).Value("implementation")})
	if err == nil {
		host.mu.Lock()
		err = instance.publishSetupLocked(prepared)
		host.mu.Unlock()
	}
	observations := host.Observations()
	if err != nil {
		instance.failPreparation(err)
	}
	testcheck.NoError(t, err)
	if len(observations) != 1 || observations[0].State != Ready {
		t.Fatalf("published setup was observable before readiness committed: %+v", observations)
	}
}

func TestActivationReadsOriginalProviderCancellation(t *testing.T) {
	for _, notification := range []string{"queued", "delivered"} {
		t.Run(notification, func(t *testing.T) {
			host, err := New(t.Context(), Config{})
			testcheck.NoError(t, err)
			defer host.Close(context.Background())
			input, err := NewContract[string]("preparation.provider", "1")
			testcheck.NoError(t, err)
			testcheck.NoError(t, host.Register(input))
			revision := framevalue.Hash([]byte("original provider cancellation"))
			providerRef := ExportRef{InstallationID: "graph", Release: revision, UnitID: "provider", Export: "value", Contract: input.Ref()}
			var provider *unitInstance
			var activated atomic.Int32
			plugin, err := Define(Definition{Revision: revision, Units: []Unit{
				{
					Declaration: UnitDeclaration{ID: "provider", Profile: NativeGo, Exports: []ExportDeclaration{{Name: "value", Contract: input.Ref()}}},
					Setup: func(_ context.Context, setup Setup) ([]ExportValue, error) {
						provider = setup.instance
						return []ExportValue{Export("value", input).Value("original")}, nil
					},
				},
				{
					Declaration: UnitDeclaration{ID: "consumer", Profile: NativeGo, Imports: []ImportDeclaration{{Slot: "input", Contract: input.Ref(), Fixed: []ExportRef{providerRef}}}},
					Setup: func(_ context.Context, setup Setup) ([]ExportValue, error) {
						if err := setup.OnActivate(func(context.Context) error { activated.Add(1); return nil }); err != nil {
							return nil, err
						}
						// Either notification order must preserve the same binding failure.
						host.mu.Lock()
						for _, stop := range provider.stops {
							if !stop() {
								host.mu.Unlock()
								return nil, errors.New("provider notification ran before cancellation")
							}
						}
						if notification == "queued" {
							for _, stop := range setup.instance.stops {
								if !stop() {
									host.mu.Unlock()
									return nil, errors.New("consumer notification ran before cancellation")
								}
							}
						}
						provider.lifetime.Cancel(errors.New("original provider stopped"))
						host.mu.Unlock()
						if notification == "delivered" {
							wait, cancel := context.WithTimeout(t.Context(), 5*time.Second)
							defer cancel()
							select {
							case <-setup.Context().Done():
							case <-wait.Done():
								return nil, context.Cause(wait)
							}
						}
						return nil, nil
					},
				},
			}})
			testcheck.NoError(t, err)
			record, err := host.Install(t.Context(), InstallationConfig{ID: "graph", Plugin: plugin, Enabled: true})
			testcheck.NoError(t, err)
			if _, err := host.ActivateUnit(t.Context(), "", record.Unit("consumer")); !errors.Is(err, ErrStaleBinding) || activated.Load() != 0 {
				t.Fatalf("original provider cancellation did not fence activation: activations=%d error=%v", activated.Load(), err)
			}
		})
	}
}
