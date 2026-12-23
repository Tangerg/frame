package host_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Tangerg/frame/internal/testcheck"
	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/sdk/go"
	"github.com/Tangerg/frame/sdk/go/value"
)

func optionalExport(t *testing.T, host framehost.Host, contract frame.Contract[string], id string) frame.ExportRef {
	t.Helper()
	plugin := installNative(t, host, id, frame.Unit{
		Declaration: frame.UnitDeclaration{ID: "main", Profile: frame.NativeGo, Exports: []frame.ExportDeclaration{{Name: "value", Contract: contract.Ref()}}},
		Setup: func(context.Context, frame.Setup) ([]frame.ExportValue, error) {
			return []frame.ExportValue{frame.Export("value", contract).Value(id)}, nil
		},
	})
	return source(id, plugin, "main", "value", contract.Ref())
}

func TestDeclarationPlanRechecksOptionalAbsenceAtAdmission(t *testing.T) {
	for _, boundary := range []string{"activate", "acquire unit", "business commit"} {
		t.Run(boundary, func(t *testing.T) {
			ctx := testContext(t)
			host := testHost(t, framehost.Config{})
			output, _ := frame.NewContract[string]("example.consumer", "1")
			optional, _ := frame.NewContract[string]("example.optional", "1")
			testcheck.NoError(t, host.Register(output, optional))
			var setups atomic.Int64
			consumer := installNative(t, host, "consumer", frame.Unit{
				Declaration: frame.UnitDeclaration{ID: "main", Profile: frame.NativeGo, Exports: []frame.ExportDeclaration{{Name: "value", Contract: output.Ref()}}, Imports: []frame.ImportDeclaration{{Slot: "optional", Contract: optional.Ref(), Optional: true}}},
				Setup: func(_ context.Context, setup frame.Setup) ([]frame.ExportValue, error) {
					setups.Add(1)
					value, found, err := frame.Optional("optional", optional).Get(setup)
					if err != nil {
						return nil, err
					}
					if !found {
						value = "absent"
					}
					return []frame.ExportValue{frame.Export("value", output).Value(value)}, nil
				},
			})
			root := source("consumer", consumer, "main", "value", output.Ref())
			var plan framehost.BindingPlan
			var err error
			switch boundary {
			case "activate":
				plan, err = host.Plan(ctx, exportRoots(root))
			case "acquire unit":
				plan, err = host.Plan(ctx, unitRoot(root.UnitRef))
			case "business commit":
				plan, err = host.Plan(ctx, exportRoots(root))
			}
			testcheck.NoError(t, err)
			optionalExport(t, host, optional, "late")
			committed := false
			switch boundary {
			case "activate":
				_, err = host.Activate(ctx, plan)
			case "acquire unit":
				owner, scope := ownerAndScope(t, host)
				var use framehost.Use
				use, err = host.Acquire(ctx, plan, framehost.UseConfig{Owner: owner, Scope: scope})
				if use.Valid() {
					t.Fatal("stale plan received a partial Use")
				}
			case "business commit":
				err = host.Admission().Admit(ctx, func(admitted context.Context) error {
					if _, err := host.ValidatePlanUnder(admitted, plan); err != nil {
						return err
					}
					committed = true
					return nil
				})
			}
			if !errors.Is(err, framehost.ErrStaleBinding) || setups.Load() != 0 || committed {
				t.Fatalf("preparation absence escaped revalidation: %v; setups=%d; committed=%v", err, setups.Load(), committed)
			}
			fresh, err := host.Plan(ctx, exportRoots(root))
			testcheck.NoError(t, err)
			owner, scope := ownerAndScope(t, host)
			use, err := host.Acquire(ctx, fresh, framehost.UseConfig{Owner: owner, Scope: scope})
			testcheck.NoError(t, err)
			testcheck.NoError(t, framehost.BorrowExport(ctx, use, root, func(_ context.Context, value string) error {
				testcheck.Equal(t, value, "late", "fresh plan did not use the newly admitted provider")
				return nil
			}))
		})
	}
}

func TestExplicitBindingDoesNotReadUnchosenProviders(t *testing.T) {
	for _, selection := range []string{"selected", "absent"} {
		t.Run(selection, func(t *testing.T) {
			ctx := testContext(t)
			h := testHost(t, framehost.Config{})
			contract, err := frame.NewContract[string]("example.explicit", "1")
			testcheck.NoError(t, err)
			testcheck.NoError(t, h.Register(contract))
			var providers []frame.ExportRef
			if selection == "selected" {
				providers = append(providers, optionalExport(t, h, contract, selection))
			}
			consumer := installNative(t, h, "consumer", frame.Unit{
				Declaration: frame.UnitDeclaration{
					ID: "main", Profile: frame.NativeGo,
					Imports: []frame.ImportDeclaration{{Slot: "input", Contract: contract.Ref(), Optional: true}},
					Exports: []frame.ExportDeclaration{{Name: "result", Contract: contract.Ref()}},
				},
				Setup: func(_ context.Context, setup frame.Setup) ([]frame.ExportValue, error) {
					input, found, err := frame.Optional("input", contract).Get(setup)
					if err != nil {
						return nil, err
					}
					if !found {
						input = "absent"
					}
					return []frame.ExportValue{frame.Export("result", contract).Value(input)}, nil
				},
			})
			root := source("consumer", consumer, "main", "result", contract.Ref())
			plan, err := h.Plan(ctx, framehost.PlanRequest{Roots: []frame.ExportRef{root}, Choices: []framehost.BindingChoice{{Unit: root.UnitRef, Slot: "input", Providers: providers}}})
			testcheck.NoError(t, err)
			optionalExport(t, h, contract, "unrelated")
			owner, scope := ownerAndScope(t, h)
			use, err := h.Acquire(ctx, plan, framehost.UseConfig{Owner: owner, Scope: scope})
			testcheck.NoError(t, err)
			testcheck.NoError(t, framehost.BorrowExport(ctx, use, root, func(_ context.Context, result string) error {
				if result != selection {
					t.Errorf("explicit choice produced %q, want %q", result, selection)
				}
				return nil
			}))
		})
	}
}

func TestOptionalPreparationPremiseSurvivesSlowSetupAndActivation(t *testing.T) {
	for _, phase := range []string{"setup", "activation"} {
		t.Run(phase, func(t *testing.T) {
			ctx := testContext(t)
			host := testHost(t, framehost.Config{})
			output, _ := frame.NewContract[string]("example.preparing", "1")
			optional, _ := frame.NewContract[string]("example.optional", "1")
			testcheck.NoError(t, host.Register(output, optional))
			entered := make(chan struct{})
			resume := make(chan struct{})
			released := make(chan struct{})
			var activations atomic.Int64
			consumer := installNative(t, host, "consumer", frame.Unit{
				Declaration: frame.UnitDeclaration{ID: "main", Profile: frame.NativeGo, Exports: []frame.ExportDeclaration{{Name: "value", Contract: output.Ref()}}, Imports: []frame.ImportDeclaration{{Slot: "optional", Contract: optional.Ref(), Optional: true}}},
				Setup: func(ctx context.Context, setup frame.Setup) ([]frame.ExportValue, error) {
					if _, err := setup.Cleanup("original preparation", func() error { close(released); return nil }); err != nil {
						return nil, err
					}
					block := func(ctx context.Context) error {
						close(entered)
						select {
						case <-resume:
							return nil
						case <-ctx.Done():
							return ctx.Err()
						}
					}
					if err := setup.OnActivate(func(ctx context.Context) error {
						activations.Add(1)
						if phase == "activation" {
							return block(ctx)
						}
						return nil
					}); err != nil {
						return nil, err
					}
					if phase == "setup" {
						if err := block(ctx); err != nil {
							return nil, err
						}
					}
					return []frame.ExportValue{frame.Export("value", output).Value("absent")}, nil
				},
			})
			root := source("consumer", consumer, "main", "value", output.Ref())
			finished := make(chan error, 1)
			go func() {
				_, err := activate(ctx, host, exportRoots(root))
				finished <- err
			}()
			testcheck.Await(t, ctx, entered, "preparation did not reach its controlled boundary")
			// Another request that sees Preparing must retain the same premise.
			pending, err := host.Plan(ctx, exportRoots(root))
			testcheck.NoError(t, err)
			optionalExport(t, host, optional, "late")
			_, err = host.Activate(ctx, pending)
			testcheck.ErrorIs(t, err, framehost.ErrStaleBinding, "preparing instance froze absence before approval")
			close(resume)
			testcheck.ErrorIs(t, <-finished, framehost.ErrStaleBinding, "late preparation became public")
			if phase == "setup" && activations.Load() != 0 {
				t.Fatal("stale preparation invoked its activation callback")
			}
			if phase == "activation" && activations.Load() != 1 {
				t.Fatal("activation boundary was not exercised")
			}
			testcheck.Await(t, ctx, released, "rejected preparation did not close its original resource")
			snapshot, err := host.Snapshot(ctx, "", output.Ref())
			testcheck.NoError(t, err)
			values, err := snapshot.Candidates(output.Ref())
			if err != nil || len(values) != 0 {
				t.Fatalf("failed preparation leaked public exports: %+v, %v", values, err)
			}
		})
	}
}

func TestCommittedAbsenceRestoresExactlyBeforeFirstActivation(t *testing.T) {
	ctx := testContext(t)
	original := testHost(t, framehost.Config{})
	output, _ := frame.NewContract[string]("example.retained", "1")
	optional, _ := frame.NewContract[string]("example.optional", "1")
	testcheck.NoError(t, original.Register(output, optional))
	consumer := installNative(t, original, "consumer", frame.Unit{
		Declaration: frame.UnitDeclaration{ID: "main", Profile: frame.NativeGo, Exports: []frame.ExportDeclaration{{Name: "value", Contract: output.Ref()}}, Imports: []frame.ImportDeclaration{{Slot: "optional", Contract: optional.Ref(), Optional: true}}},
		Setup: func(_ context.Context, setup frame.Setup) ([]frame.ExportValue, error) {
			value, found, err := frame.Optional("optional", optional).Get(setup)
			if err != nil {
				return nil, err
			}
			if !found {
				value = "absent"
			}
			return []frame.ExportValue{frame.Export("value", output).Value(value)}, nil
		},
	})
	root := source("consumer", consumer, "main", "value", output.Ref())
	plan, err := original.Plan(ctx, exportRoots(root))
	testcheck.NoError(t, err)
	var retained value.JSON
	testcheck.NoError(t, original.Admission().Admit(ctx, func(admitted context.Context) error {
		binding, err := original.ValidatePlanUnder(admitted, plan)
		if err != nil {
			return err
		}
		retained, err = binding.Canonical()
		return err
	}))
	testcheck.Equal(t, len(original.Observations()), 0, "committing a binding started execution")
	_, err = original.Close(ctx)
	testcheck.NoError(t, err)
	restored := testHost(t, framehost.Config{ReadAcceptedBinding: func(_ context.Context, id string, grant framehost.ScopeGrant) (framehost.BindingSnapshot, error) {
		if id != "original" {
			return framehost.BindingSnapshot{}, framehost.ErrUnavailable
		}
		return framehost.ParseBinding(retained.Bytes())
	}})
	testcheck.NoError(t, restored.Register(output, optional))
	_, err = restored.Install(ctx, framehost.InstallationConfig{ID: "consumer", Plugin: consumer, Enabled: true})
	testcheck.NoError(t, err)
	optionalExport(t, restored, optional, "late")

	owner, scope := ownerAndScope(t, restored)
	if use, err := restored.AcquireRecord(ctx, "", "missing", framehost.UseConfig{Owner: owner, Scope: scope}); use.Valid() || !errors.Is(err, framehost.ErrUnavailable) {
		t.Fatalf("missing owner record was acquired: %v", err)
	}
	use, err := restored.AcquireRecord(ctx, "", "original", framehost.UseConfig{Owner: owner, Scope: scope})
	testcheck.NoError(t, err)
	testcheck.NoError(t, framehost.BorrowExport(ctx, use, root, func(_ context.Context, value string) error {
		testcheck.Equal(t, value, "absent", "recovery rediscovered optional providers")
		return nil
	}))
	_, err = use.Close(ctx)
	testcheck.NoError(t, err)
	testcheck.NoError(t, restored.Retire(ctx, "consumer"))
	testcheck.NoError(t, restored.WaitRetired(ctx, "consumer"))
	fresh, err := restored.Plan(ctx, exportRoots(root))
	testcheck.NoError(t, err)
	rebuilt, err := restored.Acquire(ctx, fresh, framehost.UseConfig{Owner: owner, Scope: scope})
	testcheck.NoError(t, err)
	testcheck.NoError(t, framehost.BorrowExport(ctx, rebuilt, root, func(_ context.Context, value string) error {
		testcheck.Equal(t, value, "late", "explicit rebuild did not adopt the new optional binding")
		return nil
	}))
}

func TestFixedDeclarationBindingsDoNotReadOtherProviders(t *testing.T) {
	for _, present := range []bool{false, true} {
		name := "declared absent"
		if present {
			name = "declared provider"
		}
		t.Run(name, func(t *testing.T) {
			ctx := testContext(t)
			host := testHost(t, framehost.Config{})
			output, _ := frame.NewContract[string]("example.fixed", "1")
			optional, _ := frame.NewContract[string]("example.optional", "1")
			testcheck.NoError(t, host.Register(output, optional))
			providers := []frame.ExportRef{}
			if present {
				providers = append(providers, optionalExport(t, host, optional, "selected"))
			}
			consumer := installNative(t, host, "consumer", frame.Unit{
				Declaration: frame.UnitDeclaration{ID: "main", Profile: frame.NativeGo, Exports: []frame.ExportDeclaration{{Name: "value", Contract: output.Ref()}}, Imports: []frame.ImportDeclaration{{Slot: "optional", Contract: optional.Ref(), Optional: true, Fixed: providers}}},
				Setup: func(_ context.Context, setup frame.Setup) ([]frame.ExportValue, error) {
					value, found, err := frame.Optional("optional", optional).Get(setup)
					if err != nil {
						return nil, err
					}
					if found != present || found && value != "selected" {
						return nil, errors.New("declared binding changed")
					}
					return []frame.ExportValue{frame.Export("value", output).Value(value)}, nil
				},
			})
			root := source("consumer", consumer, "main", "value", output.Ref())
			plan, err := host.Plan(ctx, exportRoots(root))
			testcheck.NoError(t, err)
			optionalExport(t, host, optional, "unselected")
			_, err = host.Activate(ctx, plan)
			testcheck.ErrorIs(t, err, nil, "unread candidate invalidated a fixed declaration")
		})
	}
}

func TestFreshPlanCannotCommitAfterAnotherSetupOwnsItsUnit(t *testing.T) {
	ctx := testContext(t)
	host := testHost(t, framehost.Config{})
	output, _ := frame.NewContract[string]("example.setup-owner", "1")
	dependency, _ := frame.NewContract[string]("example.dependency", "1")
	testcheck.NoError(t, host.Register(output, dependency))
	first := optionalExport(t, host, dependency, "first")
	second := optionalExport(t, host, dependency, "second")
	consumer := installNative(t, host, "consumer", frame.Unit{
		Declaration: frame.UnitDeclaration{ID: "main", Profile: frame.NativeGo, Exports: []frame.ExportDeclaration{{Name: "value", Contract: output.Ref()}}, Imports: []frame.ImportDeclaration{{Slot: "dependency", Contract: dependency.Ref()}}},
		Setup: func(_ context.Context, setup frame.Setup) ([]frame.ExportValue, error) {
			value, err := frame.Required("dependency", dependency).Get(setup)
			if err != nil {
				return nil, err
			}
			return []frame.ExportValue{frame.Export("value", output).Value(value)}, nil
		},
	})
	root := source("consumer", consumer, "main", "value", output.Ref())
	firstPlan, err := host.Plan(ctx, framehost.PlanRequest{Roots: []frame.ExportRef{root}, Choices: []framehost.BindingChoice{{Unit: root.UnitRef, Slot: "dependency", Providers: []frame.ExportRef{first}}}})
	testcheck.NoError(t, err)
	secondChoice := []framehost.BindingChoice{{Unit: root.UnitRef, Slot: "dependency", Providers: []frame.ExportRef{second}}}
	secondPlan, err := host.Plan(ctx, framehost.PlanRequest{Roots: []frame.ExportRef{root}, Choices: secondChoice})
	testcheck.NoError(t, err)
	prepared, err := host.Activate(ctx, secondPlan)
	testcheck.NoError(t, err)
	accepted, err := prepared.Snapshot()
	testcheck.NoError(t, err)
	_, err = host.Plan(ctx, framehost.PlanRequest{Roots: []frame.ExportRef{root}, Choices: secondChoice})
	testcheck.ErrorIs(t, err, nil, "plan did not accept the original setup choice")
	committed := false
	err = host.Admission().Admit(ctx, func(admitted context.Context) error {
		if _, err := host.ValidatePlanUnder(admitted, firstPlan); err != nil {
			return err
		}
		committed = true
		return nil
	})
	if !errors.Is(err, framehost.ErrStaleBinding) || committed {
		t.Fatalf("fresh business commit bypassed the actual setup owner: %v, committed=%v", err, committed)
	}
	_, err = host.Activate(ctx, firstPlan)
	testcheck.ErrorIs(t, err, framehost.ErrStaleBinding, "activation and business admission disagreed")
	testcheck.ErrorIs(t, host.Admission().Admit(ctx, func(admitted context.Context) error {
		return host.ValidateBindingUnder(admitted, accepted)
	}), nil, "accepted original binding was invalidated")
}

func TestRestoredUseReauthorizesTheOriginalRecordAfterPreparation(t *testing.T) {
	for _, change := range []string{"unchanged", "revoked", "rebound"} {
		t.Run(change, func(t *testing.T) {
			ctx := testContext(t)
			var original framehost.BindingSnapshot
			var refusal error
			var reads int
			h := testHost(t, framehost.Config{ReadAcceptedBinding: func(context.Context, string, framehost.ScopeGrant) (framehost.BindingSnapshot, error) {
				reads++
				return original, refusal
			}})
			entered, resume := make(chan struct{}), make(chan struct{})
			contract, _ := frame.NewContract[string]("records.text", "1")
			testcheck.NoError(t, h.Register(contract))
			plugin := installNative(t, h, "provider", frame.Unit{
				Declaration: frame.UnitDeclaration{ID: "main", Profile: frame.NativeGo, Exports: []frame.ExportDeclaration{{Name: "value", Contract: contract.Ref()}}},
				Setup: func(context.Context, frame.Setup) ([]frame.ExportValue, error) {
					close(entered)
					<-resume
					return []frame.ExportValue{frame.Export("value", contract).Value("original")}, nil
				},
			})
			plan, err := h.Plan(ctx, exportRoots(source("provider", plugin, "main", "value", contract.Ref())))
			testcheck.NoError(t, err)
			original, err = plan.Snapshot()
			testcheck.NoError(t, err)
			owner, scope := ownerAndScope(t, h)
			result := make(chan error, 1)
			go func() {
				use, err := h.AcquireRecord(ctx, "", "record", framehost.UseConfig{Owner: owner, Scope: scope})
				if use.Valid() {
					_, closeErr := use.Close(ctx)
					err = errors.Join(err, closeErr)
				}
				result <- err
			}()
			testcheck.Await(t, ctx, entered, "entered")
			err = h.Admission().Admit(ctx, func(context.Context) error {
				switch change {
				case "revoked":
					refusal = framehost.ErrUnavailable
				case "rebound":
					original.Selection = value.Hash([]byte("other"))
				}
				return nil
			})
			close(resume)
			testcheck.NoError(t, err)
			err = <-result
			var want error
			switch change {
			case "revoked":
				want = framehost.ErrUnavailable
			case "rebound":
				want = framehost.ErrStaleBinding
			}
			if !errors.Is(err, want) || reads != 2 {
				t.Fatalf("owner reads=%d, acquisition=%v, want %v", reads, err, want)
			}
		})
	}
}

func TestConsumerChoiceCannotOverrideFixedProviders(t *testing.T) {
	ctx := testContext(t)
	host := testHost(t, framehost.Config{})
	output, _ := frame.NewContract[string]("example.fixed.output", "1")
	input, _ := frame.NewContract[string]("example.fixed.input", "1")
	testcheck.NoError(t, host.Register(output, input))
	fixed := optionalExport(t, host, input, "fixed")
	other := optionalExport(t, host, input, "other")
	consumer := installNative(t, host, "consumer", frame.Unit{
		Declaration: frame.UnitDeclaration{
			ID: "main", Profile: frame.NativeGo,
			Exports: []frame.ExportDeclaration{{Name: "value", Contract: output.Ref()}},
			Imports: []frame.ImportDeclaration{{Slot: "input", Contract: input.Ref(), Fixed: []frame.ExportRef{fixed}}},
		},
		Setup: func(context.Context, frame.Setup) ([]frame.ExportValue, error) { return nil, nil },
	})
	root := source("consumer", consumer, "main", "value", output.Ref())
	choose := func(provider frame.ExportRef) []framehost.BindingChoice {
		return []framehost.BindingChoice{{Unit: root.UnitRef, Slot: "input", Providers: []frame.ExportRef{provider}}}
	}
	_, err := host.Plan(ctx, framehost.PlanRequest{Roots: []frame.ExportRef{root}, Choices: choose(other)})
	testcheck.ErrorIs(t, err, frame.ErrContractMismatch, "consumer choice replaced a fixed provider")
	_, err = host.Plan(ctx, framehost.PlanRequest{Roots: []frame.ExportRef{root}, Choices: choose(fixed)})
	testcheck.ErrorIs(t, err, frame.ErrContractMismatch, "fixed slot accepted a second choice")
	plan, err := host.Plan(ctx, exportRoots(root))
	testcheck.ErrorIs(t, err, nil, "fixed provider was refused")
	binding, err := plan.Snapshot()
	if err != nil || len(binding.Units) != 2 {
		t.Fatalf("fixed binding: %+v, %v", binding, err)
	}
}

func TestPlanRejectsChoicesOutsideItsDependencyGraph(t *testing.T) {
	ctx := testContext(t)
	host := testHost(t, framehost.Config{})
	input, _ := frame.NewContract[string]("example.choice.input", "1")
	testcheck.NoError(t, host.Register(input))
	setup := func(context.Context, frame.Setup) ([]frame.ExportValue, error) {
		t.Fatal("planning executed plugin code")
		return nil, nil
	}
	plugin := installNative(t, host, "consumer",
		frame.Unit{Declaration: frame.UnitDeclaration{ID: "root", Profile: frame.NativeGo}, Setup: setup},
		frame.Unit{Declaration: frame.UnitDeclaration{
			ID: "unreached", Profile: frame.NativeGo,
			Imports: []frame.ImportDeclaration{{Slot: "input", Contract: input.Ref(), Optional: true}},
		}, Setup: setup},
	)
	root := frame.UnitRef{InstallationID: "consumer", Release: plugin.Revision(), UnitID: "root"}
	unreached := root
	unreached.UnitID = "unreached"
	choice := []framehost.BindingChoice{{Unit: unreached, Slot: "input"}}
	_, err := host.Plan(ctx, framehost.PlanRequest{UnitRoots: []frame.UnitRef{unreached}, Choices: choice})
	testcheck.ErrorIs(t, err, nil, "choice for a reachable slot was rejected")
	if plan, err := host.Plan(ctx, framehost.PlanRequest{UnitRoots: []frame.UnitRef{root}, Choices: choice}); plan.Valid() || !errors.Is(err, frame.ErrInvalid) {
		t.Fatalf("plan silently accepted an unused choice: %v", err)
	}
}

func TestDeclaredExportsListOnlyEnabledInstallations(t *testing.T) {
	ctx := testContext(t)
	host := testHost(t, framehost.Config{})
	contract, _ := frame.NewContract[string]("example.declared", "1")
	testcheck.NoError(t, host.Register(contract))
	testcheck.Equal(t, len(host.DeclaredExports(contract.Ref())), 0, "new contract has a provider")
	enabled := optionalExport(t, host, contract, "enabled")
	disabled := optionalExport(t, host, contract, "disabled")
	declared := host.DeclaredExports(contract.Ref())
	if len(declared) != 2 || declared[0] != disabled || declared[1] != enabled {
		t.Fatalf("enabled declarations are out of order: %+v", declared)
	}
	declared[0] = enabled
	if fresh := host.DeclaredExports(contract.Ref()); len(fresh) != 2 || fresh[0] != disabled {
		t.Fatalf("caller changed the installation projection: %+v", fresh)
	}
	testcheck.NoError(t, host.Disable(ctx, "disabled", nil))
	if current := host.DeclaredExports(contract.Ref()); len(current) != 1 || current[0] != enabled {
		t.Fatalf("disabled installation remained a candidate: %+v", current)
	}
	testcheck.NoError(t, host.Enable(ctx, "disabled", nil))
	if current := host.DeclaredExports(contract.Ref()); len(current) != 2 || current[0] != disabled || current[1] != enabled {
		t.Fatalf("re-enabled installation did not become a candidate: %+v", current)
	}
	testcheck.NoError(t, host.Uninstall(ctx, "enabled", nil))
	if current := host.DeclaredExports(contract.Ref()); len(current) != 1 || current[0] != disabled {
		t.Fatalf("installation changes did not reach candidate reads: %+v", current)
	}
	replacement, err := frame.Define(frame.Definition{Revision: value.Hash([]byte("replacement"))})
	testcheck.NoError(t, err)
	testcheck.NoError(t, host.Replace(ctx, "disabled", replacement, nil, nil))
	if current := host.DeclaredExports(contract.Ref()); len(current) != 0 {
		t.Fatalf("replacement without exports left the original declarations: %+v", current)
	}
}

func TestPreparedPlanRechecksOpenSelectionAtUseHandoff(t *testing.T) {
	ctx := testContext(t)
	h := testHost(t, framehost.Config{})
	input, err := frame.NewContract[string]("example.late-input", "1")
	testcheck.NoError(t, err)
	testcheck.NoError(t, h.Register(input))
	plugin := installNative(t, h, "consumer", frame.Unit{
		Declaration: frame.UnitDeclaration{ID: "index", Profile: frame.NativeGo, Imports: []frame.ImportDeclaration{{Slot: "maybe", Contract: input.Ref(), Optional: true}}},
		Setup:       func(context.Context, frame.Setup) ([]frame.ExportValue, error) { return nil, nil },
	})
	root := frame.UnitRef{InstallationID: "consumer", Release: plugin.Revision(), UnitID: "index"}
	declared, err := h.Plan(ctx, unitRoot(root))
	testcheck.NoError(t, err)
	prepared, err := h.Activate(ctx, declared)
	testcheck.NoError(t, err)
	optionalExport(t, h, input, "late")
	owner, scope := ownerAndScope(t, h)
	if use, err := h.Acquire(ctx, prepared, framehost.UseConfig{Owner: owner, Scope: scope}); use.Valid() || !errors.Is(err, framehost.ErrStaleBinding) {
		t.Fatalf("prepared plan lost its original candidate read: use %t, error %v", use.Valid(), err)
	}
}

func TestHandoffRefusesAGraphThatChangedWhileAnotherRootPrepared(t *testing.T) {
	for _, scenario := range []struct{ entry, change string }{
		{"acquire", "candidate appeared"},
		{"activate", "candidate appeared"},
		{"activate", "prepared root withdrawn"},
	} {
		t.Run(scenario.entry+"/"+scenario.change, func(t *testing.T) {
			ctx := testContext(t)
			h := testHost(t, framehost.Config{})
			output, _ := frame.NewContract[string]("example.output", "1")
			optional, _ := frame.NewContract[string]("example.optional", "1")
			testcheck.NoError(t, h.Register(output, optional))
			entered, resume := make(chan struct{}), make(chan struct{})
			plugin := installNative(t, h, "roots", frame.Unit{
				Declaration: frame.UnitDeclaration{ID: "fast", Profile: frame.NativeGo,
					Imports: []frame.ImportDeclaration{{Slot: "optional", Contract: optional.Ref(), Optional: true}},
					Exports: []frame.ExportDeclaration{{Name: "value", Contract: output.Ref()}}},
				Setup: func(context.Context, frame.Setup) ([]frame.ExportValue, error) {
					return []frame.ExportValue{frame.Export("value", output).Value("fast")}, nil
				},
			}, frame.Unit{
				Declaration: frame.UnitDeclaration{ID: "slow", Profile: frame.NativeGo,
					Exports: []frame.ExportDeclaration{{Name: "value", Contract: output.Ref()}}},
				Setup: func(context.Context, frame.Setup) ([]frame.ExportValue, error) {
					close(entered)
					select {
					case <-resume:
						return []frame.ExportValue{frame.Export("value", output).Value("slow")}, nil
					case <-ctx.Done():
						return nil, ctx.Err()
					}
				},
			})
			fast := source("roots", plugin, "fast", "value", output.Ref())
			plan, err := h.Plan(ctx, exportRoots(fast, source("roots", plugin, "slow", "value", output.Ref())))
			testcheck.NoError(t, err)
			owner, scope := ownerAndScope(t, h)
			finished := make(chan error, 1)
			go func() {
				var err error
				if scenario.entry == "acquire" {
					_, err = h.Acquire(ctx, plan, framehost.UseConfig{Owner: owner, Scope: scope})
				} else {
					_, err = h.Activate(ctx, plan)
				}
				finished <- err
			}()
			testcheck.Await(t, ctx, entered, "entered")
			prepared, err := activate(ctx, h, exportRoots(fast))
			testcheck.NoError(t, err)
			if scenario.change == "candidate appeared" {
				optionalExport(t, h, optional, "late")
			} else {
				original, err := prepared.RootInstance()
				testcheck.NoError(t, err)
				testcheck.NoError(t, h.RetireInstance(ctx, original))
			}
			close(resume)
			testcheck.ErrorIs(t, <-finished, framehost.ErrStaleBinding, "handoff of the changed graph")
		})
	}
}

func TestPlanImportFailureKeepsOriginalCandidates(t *testing.T) {
	ctx := testContext(t)
	host := testHost(t, framehost.Config{})
	service, err := frame.NewContract[string]("example.import-diagnostic", "1")
	testcheck.NoError(t, err)
	testcheck.NoError(t, host.Register(service))
	var setups atomic.Int64
	setup := func(context.Context, frame.Setup) ([]frame.ExportValue, error) {
		setups.Add(1)
		return []frame.ExportValue{frame.Export("value", service).Value("value")}, nil
	}
	providers := make([]frame.ExportRef, 0, 2)
	for _, id := range []string{"first", "second"} {
		plugin := installNative(t, host, id, frame.Unit{
			Declaration: frame.UnitDeclaration{ID: "provider", Profile: frame.NativeGo, Exports: []frame.ExportDeclaration{{Name: "value", Contract: service.Ref()}}},
			Setup:       setup,
		})
		providers = append(providers, source(id, plugin, "provider", "value", service.Ref()))
	}
	required := frame.ImportRequirement{Slot: "formatter", Contract: service.Ref()}
	consumer := installNative(t, host, "consumer", frame.Unit{
		Declaration: frame.UnitDeclaration{ID: "main", Profile: frame.NativeGo, Imports: frame.DeclareImports([]frame.ImportRequirement{required})},
		Setup:       setup,
	})
	root := frame.UnitRef{InstallationID: "consumer", Release: consumer.Revision(), UnitID: "main"}
	_, failure := host.Plan(ctx, unitRoot(root))
	var detail framehost.ImportFailure
	if !errors.Is(failure, framehost.ErrAmbiguous) || !errors.As(failure, &detail) {
		t.Fatalf("ambiguous plan did not expose its original import: %v", failure)
	}
	if detail.Consumer() != root || detail.Import() != required || !slices.Equal(detail.Providers(), providers) {
		t.Fatalf("wrong captured import: %s, %+v, %+v", detail.Consumer(), detail.Import(), detail.Providers())
	}
	if !strings.Contains(failure.Error(), root.String()) || !strings.Contains(failure.Error(), required.Slot) {
		t.Fatalf("human diagnostic lost consumer or slot: %v", failure)
	}
	encoded, err := json.Marshal(detail)
	testcheck.NoError(t, err)
	var projection struct {
		Consumer  frame.UnitRef           `json:"consumer"`
		Import    frame.ImportRequirement `json:"import"`
		Providers []frame.ExportRef       `json:"providers"`
	}
	testcheck.NoError(t, json.Unmarshal(encoded, &projection))
	if projection.Consumer != root || projection.Import != required || !slices.Equal(projection.Providers, providers) {
		t.Fatalf("json lost original import facts: %s", encoded)
	}
	returned := detail.Providers()
	returned[0] = frame.ExportRef{}
	detail = framehost.ImportFailure{}
	testcheck.NoError(t, host.Disable(ctx, "first", nil))
	_, err = host.Plan(ctx, unitRoot(root))
	testcheck.ErrorIs(t, err, nil, "remaining provider did not resolve a fresh plan")
	if !errors.As(failure, &detail) {
		t.Fatal("replacing the read handle changed the original failure")
	}
	retained, err := json.Marshal(detail)
	if err != nil || string(retained) != string(encoded) {
		t.Fatalf("later selection or caller mutation rewrote the failure: %s, %v", retained, err)
	}
	if setups.Load() != 0 || len(host.Observations()) != 0 {
		t.Fatal("explaining a plan started plugin code")
	}
}

func TestPlanImportFailureDistinguishesExplicitCardinalityFromCollections(t *testing.T) {
	ctx := testContext(t)
	host := testHost(t, framehost.Config{})
	service, err := frame.NewContract[string]("example.selected-service", "1")
	testcheck.NoError(t, err)
	point, err := frame.NewPoint[string, string]("example.selected-point", "1")
	testcheck.NoError(t, err)
	testcheck.NoError(t, host.Register(service, point))
	setup := func(context.Context, frame.Setup) ([]frame.ExportValue, error) {
		t.Fatal("planning executed plugin code")
		return nil, nil
	}
	var services, contributions []frame.ExportRef
	for _, id := range []string{"first", "second"} {
		plugin := installNative(t, host, id, frame.Unit{
			Declaration: frame.UnitDeclaration{ID: "provider", Profile: frame.NativeGo, Exports: []frame.ExportDeclaration{
				{Name: "service", Contract: service.Ref()},
				{Name: "contribution", Contract: point.Ref()},
			}},
			Setup: setup,
		})
		services = append(services, source(id, plugin, "provider", "service", service.Ref()))
		contributions = append(contributions, source(id, plugin, "provider", "contribution", point.Ref()))
	}
	consumer := installNative(t, host, "consumer",
		frame.Unit{Declaration: frame.UnitDeclaration{ID: "single", Profile: frame.NativeGo, Imports: []frame.ImportDeclaration{{Slot: "input", Contract: service.Ref()}}}, Setup: setup},
		frame.Unit{Declaration: frame.UnitDeclaration{ID: "collection", Profile: frame.NativeGo, Imports: []frame.ImportDeclaration{{Slot: "input", Contract: point.Ref()}}}, Setup: setup},
	)
	single := frame.UnitRef{InstallationID: "consumer", Release: consumer.Revision(), UnitID: "single"}
	choices := []framehost.BindingChoice{{Unit: single, Slot: "input", Providers: slices.Clone(services)}}
	_, failure := host.Plan(ctx, framehost.PlanRequest{UnitRoots: []frame.UnitRef{single}, Choices: choices})
	var detail framehost.ImportFailure
	if !errors.Is(failure, frame.ErrInvalid) || errors.Is(failure, framehost.ErrAmbiguous) || !errors.As(failure, &detail) {
		t.Fatalf("explicit service cardinality was misclassified: %v", failure)
	}
	choices[0].Providers[0] = frame.ExportRef{}
	if detail.Consumer() != single || !slices.Equal(detail.Providers(), services) {
		t.Fatalf("explicit refusal did not capture its original choice: %+v", detail.Providers())
	}
	choices[0].Providers = nil
	_, failure = host.Plan(ctx, framehost.PlanRequest{UnitRoots: []frame.UnitRef{single}, Choices: choices})
	if !errors.Is(failure, framehost.ErrUnavailable) || !errors.As(failure, &detail) || len(detail.Providers()) != 0 {
		t.Fatalf("explicit required absence lost its refusal: %v", failure)
	}
	collection := frame.UnitRef{InstallationID: "consumer", Release: consumer.Revision(), UnitID: "collection"}
	for _, chosen := range [][]frame.ExportRef{nil, {contributions[1], contributions[0]}} {
		var choices []framehost.BindingChoice
		want := contributions
		if chosen != nil {
			choices = []framehost.BindingChoice{{Unit: collection, Slot: "input", Providers: chosen}}
			want = chosen
		}
		plan, err := host.Plan(ctx, framehost.PlanRequest{UnitRoots: []frame.UnitRef{collection}, Choices: choices})
		testcheck.ErrorIs(t, err, nil, "point collection was rejected as an ambiguous service")
		binding, err := plan.Snapshot()
		testcheck.NoError(t, err)
		found := false
		for _, unit := range binding.Units {
			if unit.Source == collection {
				found = true
				if len(unit.Imports) != 1 || !slices.Equal(unit.Imports[0].Providers, want) {
					t.Fatalf("collection lost the accepted provider order: %+v", unit.Imports)
				}
			}
		}
		if !found {
			t.Fatal("plan lost its collection consumer")
		}
	}
}
