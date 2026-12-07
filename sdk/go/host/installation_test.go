package host_test

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"
	"testing/synctest"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	"github.com/Tangerg/frame/sdk/go/value"
)

type observedInstallationStore struct {
	resultStore
	commits int
}

func (s *observedInstallationStore) CommitInstallation(ctx context.Context, change framehost.InstallationChange) (framehost.CommitState, error) {
	s.commits++
	return s.resultStore.CommitInstallation(ctx, change)
}

func TestInstallationRevalidatesAfterRetentionRead(t *testing.T) {
	for _, boundary := range []struct {
		name         string
		cancellation bool
	}{
		{name: "cancellation", cancellation: true},
		{name: "recovery"},
	} {
		for _, persistence := range []struct {
			name      string
			withStore bool
		}{
			{name: "memory"},
			{name: "store", withStore: true},
		} {
			for _, operation := range []struct {
				name    string
				replace bool
			}{
				{name: "uninstall"},
				{name: "replace", replace: true},
			} {
				t.Run(boundary.name+"/"+persistence.name+"/"+operation.name, func(t *testing.T) {
					storage := &observedInstallationStore{resultStore: resultStore{state: framehost.Committed}}
					config := framehost.Config{}
					if persistence.withStore {
						config.Authority = installationAuthority(storage)
					}
					host := testHost(t, config)
					original, err := framehost.Define(framehost.Definition{Revision: value.Hash([]byte("original"))})
					testcheck.NoError(t, err)
					_, err = host.Install(t.Context(), framehost.InstallationConfig{ID: "original", Plugin: original})
					testcheck.NoError(t, err)
					replacement, err := framehost.Define(framehost.Definition{Revision: value.Hash([]byte("replacement"))})
					testcheck.NoError(t, err)
					apply := func(ctx context.Context) error { return host.Uninstall(ctx, "original") }
					if operation.replace {
						apply = func(ctx context.Context) error { return host.Replace(ctx, "original", replacement, nil) }
					}
					ctx, cancel := context.WithCancelCause(t.Context())
					defer cancel(nil)
					cause := errors.New("admission invalidated during retention read")
					expected := framehost.ErrRecoveryRequired
					invalidate := func() { host.Admission().RequireRecovery(cause) }
					if boundary.cancellation {
						expected = context.Canceled
						invalidate = func() { cancel(cause) }
					}
					owner := framehost.UseOwner{ID: "consumer.documents", Held: func(context.Context, framehost.InstallationID) ([]value.Digest, error) {
						invalidate()
						return nil, nil
					}}
					testcheck.NoError(t, host.Admission().RegisterUseOwner(owner))
					commits := storage.commits
					err = apply(ctx)
					if !errors.Is(err, expected) || !errors.Is(err, cause) || framehost.InstallationConclusion(err) != framehost.NotCommitted {
						t.Errorf("invalidated retention read authorized a commit: conclusion=%s, error=%v", framehost.InstallationConclusion(err), err)
					}
					if record, found := host.Installation("original"); !found || record.Release != original.Revision() {
						t.Errorf("invalidated request changed the original installation: found=%t, record=%+v", found, record)
					}
					if storage.commits != commits {
						t.Errorf("invalidated request entered storage: commits=%d, original=%d", storage.commits, commits)
					}
					if err := host.Admission().RecoveryError(); boundary.cancellation && err != nil {
						t.Errorf("cancellation before commit required recovery: %v", err)
					} else if !boundary.cancellation && !errors.Is(err, cause) {
						t.Errorf("original recovery barrier changed: %v", err)
					}
					invalidate = func() {}
					if !boundary.cancellation {
						testcheck.NoError(t, host.Admission().Recover(t.Context(), func(context.Context) error { return nil }))
					}
					if err := apply(t.Context()); err != nil {
						t.Errorf("new request could not apply its own transition: %v", err)
					}
				})
			}
		}
	}
}

func TestNativeReleaseKeepsOneOriginalDefinition(t *testing.T) {
	store := newRestorationStore()
	h := testHost(t, framehost.Config{Authority: installationAuthority(store)})
	contract, err := framehost.NewContract[string]("native.definition", "1")
	testcheck.NoError(t, err)
	testcheck.NoError(t, h.Register(contract))
	release := value.Hash([]byte("native-definition"))
	define := func(result string) *framehost.Plugin {
		t.Helper()
		plugin, err := framehost.Define(framehost.Definition{Revision: release, Units: []framehost.Unit{{
			Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo, Exports: []framehost.ExportDeclaration{{Name: "read", Contract: contract.Ref()}}},
			Setup: func(context.Context, framehost.Setup) ([]framehost.ExportValue, error) {
				return []framehost.ExportValue{framehost.Export("read", contract).Value(result)}, nil
			},
		}}})
		testcheck.NoError(t, err)
		return plugin
	}
	original, replacement := define("original"), define("replacement")
	alias := *original
	first, err := h.Install(t.Context(), framehost.InstallationConfig{ID: "first", Plugin: original, Enabled: true})
	testcheck.NoError(t, err)
	second, err := h.Install(t.Context(), framehost.InstallationConfig{ID: "second", Plugin: &alias, Enabled: true})
	if err != nil {
		t.Fatalf("another installation could not reuse the original definition: %v", err)
	}
	_, err = h.Install(t.Context(), framehost.InstallationConfig{ID: "third", Plugin: replacement})
	testcheck.ErrorIs(t, err, frame.ErrContractMismatch, "another implementation claimed the original release")
	_, err = h.Update(t.Context(), first, framehost.InstallationConfig{ID: first.ID, Plugin: replacement, Enabled: true})
	testcheck.ErrorIs(t, err, frame.ErrContractMismatch, "an update accepted a different definition as a no-op")
	store.setRecords(first, second)
	testcheck.ErrorIs(t, h.Restore(t.Context(), []*framehost.Plugin{original, replacement}), frame.ErrContractMismatch, "restoration selected between two definitions of one release")
	testcheck.ErrorIs(t, h.Restore(t.Context(), []*framehost.Plugin{replacement}), frame.ErrContractMismatch, "restoration replaced the original code under the same release")
	if err := h.Restore(t.Context(), []*framehost.Plugin{original, &alias}); err != nil {
		t.Fatalf("restoration refused copies of the original definition: %v", err)
	}
}

func TestRetiringInstanceRetainsItsReleaseDefinition(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := testHost(t, framehost.Config{})
		release := value.Hash([]byte("native-worker"))
		declaration := framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo}
		var resource frame.ResourceHandle
		original, err := framehost.Define(framehost.Definition{Revision: release, Units: []framehost.Unit{{
			Declaration: declaration,
			Setup: func(_ context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
				var err error
				resource, err = setup.Own(frame.Resource{Name: "worker", Close: func(context.Context) (frame.ReleaseState, error) {
					return frame.ResourceUnconfirmed, nil
				}})
				return nil, err
			},
		}}})
		testcheck.NoError(t, err)
		replacement, err := framehost.Define(framehost.Definition{Revision: release, Units: []framehost.Unit{{
			Declaration: declaration,
			Setup:       func(context.Context, framehost.Setup) ([]framehost.ExportValue, error) { return nil, nil },
		}}})
		testcheck.NoError(t, err)
		record, err := h.Install(t.Context(), framehost.InstallationConfig{ID: "original", Plugin: original, Enabled: true})
		testcheck.NoError(t, err)
		grant, err := h.Admission().OpenScope(t.Context(), "worker-owner")
		testcheck.NoError(t, err)
		running, err := h.StartUnit(t.Context(), grant, record.Unit(declaration.ID))
		testcheck.NoError(t, err)
		defer func() {
			testcheck.Check(t, resource.ConfirmReleased(nil))
			testcheck.Check(t, h.WaitInstanceRetired(t.Context(), running.ID()))
		}()
		testcheck.NoError(t, h.Uninstall(t.Context(), record.ID))
		synctest.Wait()
		_, err = h.Install(t.Context(), framehost.InstallationConfig{ID: "replacement", Plugin: replacement})
		testcheck.ErrorIs(t, err, frame.ErrContractMismatch, "another definition claimed a release still in use")
		if _, err := h.Install(t.Context(), framehost.InstallationConfig{ID: "reinstalled", Plugin: original}); err != nil {
			t.Errorf("the original definition could not be reinstalled: %v", err)
		}
	})
}

func TestDeclaredPlanCannotActivateReplacementNativeCode(t *testing.T) {
	h := testHost(t, framehost.Config{})
	release := value.Hash([]byte("native-plan"))
	unit := framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo}
	define := func(calls *int) *framehost.Plugin {
		t.Helper()
		plugin, err := framehost.Define(framehost.Definition{Revision: release, Units: []framehost.Unit{{
			Declaration: unit,
			Setup: func(context.Context, framehost.Setup) ([]framehost.ExportValue, error) {
				(*calls)++
				return nil, nil
			},
		}}})
		testcheck.NoError(t, err)
		return plugin
	}
	var original, replacement int
	config := framehost.InstallationConfig{ID: "worker", Plugin: define(&original), Enabled: true}
	record, err := h.Install(t.Context(), config)
	testcheck.NoError(t, err)
	root := record.Unit(unit.ID)
	plan, err := h.PlanUnit(t.Context(), "", root, nil)
	testcheck.NoError(t, err)
	testcheck.NoError(t, h.Uninstall(t.Context(), config.ID))
	config.Plugin = define(&replacement)
	_, err = h.Install(t.Context(), config)
	testcheck.NoError(t, err)
	_, err = h.ActivatePlan(t.Context(), "", plan)
	testcheck.ErrorIs(t, err, framehost.ErrStaleBinding, "retained plan admitted another definition")
	if original != 0 || replacement != 0 {
		t.Fatal("stale plan entered author code")
	}
	if _, err := h.ActivateUnit(t.Context(), "", root); err != nil || replacement != 1 {
		t.Fatalf("current declaration activation: calls=%d, error=%v", replacement, err)
	}
}

type planDriver struct {
	profile      framehost.Profile
	preparations int
}

func (d *planDriver) Profile() framehost.Profile { return d.profile }

func (d *planDriver) Prepare(context.Context, framehost.Setup) ([]framehost.ExportValue, error) {
	d.preparations++
	return nil, nil
}

func TestDeclaredPlanCannotActivateReplacementDriver(t *testing.T) {
	first := &planDriver{profile: framehost.LocalProcess}
	replacement := &planDriver{profile: framehost.StaticResource}
	h := testHost(t, framehost.Config{Drivers: []framehost.Driver{first, replacement}})
	release := value.Hash([]byte("driver-plan"))
	const unitID framehost.UnitID = "main"
	install := func(profile framehost.Profile) framehost.InstallationRecord {
		t.Helper()
		plugin, err := framehost.Define(framehost.Definition{Revision: release, Units: []framehost.Unit{{
			Declaration: framehost.UnitDeclaration{ID: unitID, Profile: profile},
		}}})
		testcheck.NoError(t, err)
		record, err := h.Install(t.Context(), framehost.InstallationConfig{ID: "worker", Plugin: plugin, Enabled: true})
		testcheck.NoError(t, err)
		return record
	}
	original := install(first.Profile())
	root := original.Unit(unitID)
	plan, err := h.PlanUnit(t.Context(), "", root, nil)
	testcheck.NoError(t, err)
	testcheck.NoError(t, h.Uninstall(t.Context(), original.ID))
	install(replacement.Profile())
	testcheck.ErrorIs(t, h.Admission().Admit(t.Context(), func(ctx context.Context) error {
		_, err := h.ValidatePlanUnder(ctx, plan)
		return err
	}), framehost.ErrStaleBinding, "retained plan could authorize a business record")
	_, err = h.ActivatePlan(t.Context(), "", plan)
	testcheck.ErrorIs(t, err, framehost.ErrStaleBinding, "retained plan reached another driver")
	if first.preparations != 0 || replacement.preparations != 0 {
		t.Fatal("stale plan entered driver preparation")
	}
	if _, err := h.ActivateUnit(t.Context(), "", root); err != nil || replacement.preparations != 1 {
		t.Fatalf("current driver activation: calls=%d, error=%v", replacement.preparations, err)
	}
}

func TestInstallationRetainsItsCapturedPlugin(t *testing.T) {
	for _, operation := range []string{"install", "update", "replace", "restore"} {
		t.Run(operation, func(t *testing.T) {
			ctx := t.Context()
			store := newRestorationStore()
			host, err := framehost.New(ctx, framehost.Config{Authority: installationAuthority(store)})
			testcheck.NoError(t, err)
			t.Cleanup(func() {
				if outcome, err := host.Close(context.Background()); err != nil || !outcome.Released {
					t.Errorf("host close: %+v, %v", outcome, err)
				}
			})
			contract, err := framehost.NewContract[string]("captured.plugin", "1")
			testcheck.NoError(t, err)
			testcheck.NoError(t, host.Register(contract))
			define := func(revision, result string) *framehost.Plugin {
				t.Helper()
				plugin, err := framehost.Define(framehost.Definition{Revision: value.Hash([]byte(revision)), Units: []framehost.Unit{{
					Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo, Exports: []framehost.ExportDeclaration{{Name: "result", Contract: contract.Ref()}}},
					Setup: func(context.Context, framehost.Setup) ([]framehost.ExportValue, error) {
						return []framehost.ExportValue{framehost.Export("result", contract).Value(result)}, nil
					},
				}}})
				testcheck.NoError(t, err)
				return plugin
			}
			original := define("original-release", "original implementation")
			expected := framehost.InstallationRecord{ID: "captured", Release: original.Revision(), Enabled: true}
			config := framehost.InstallationConfig{ID: expected.ID, Plugin: original, Enabled: true}
			switch operation {
			case "install":
				_, err = host.Install(ctx, config)
			case "update", "replace":
				var previous framehost.InstallationRecord
				previous, err = host.Install(ctx, framehost.InstallationConfig{ID: expected.ID, Plugin: define("previous-release", "previous implementation"), Enabled: true})
				if err == nil {
					if operation == "update" {
						_, err = host.Update(ctx, previous, config)
					} else {
						err = host.Replace(ctx, expected.ID, original, nil)
					}
				}
			case "restore":
				store.setRecords(expected)
				err = host.Restore(ctx, []*framehost.Plugin{original})
			}
			testcheck.NoError(t, err)
			*original = *define("replacement-release", "replacement implementation")
			record, exists := host.Installation(expected.ID)
			if !exists || !reflect.DeepEqual(record, expected) {
				t.Fatalf("captured record changed: %+v", record)
			}
			source := framehost.ExportRef{InstallationID: record.ID, Release: record.Release, UnitID: "main", Export: "result", Contract: contract.Ref()}
			plan, err := host.Plan(ctx, source)
			testcheck.NoError(t, err)
			scope, err := host.Admission().OpenScope(ctx, "capture.consumer")
			testcheck.NoError(t, err)
			testcheck.NoError(t, host.WithUse(ctx, scope, plan, func(use framehost.Use) error {
				return framehost.BorrowExport(ctx, use, source, func(_ context.Context, got string) error {
					if got != "original implementation" {
						t.Errorf("captured release executed %q", got)
					}
					return nil
				})
			}))
		})
	}
}

func TestInstallationRefusalRetainsTheUseAndItsOriginalProvider(t *testing.T) {
	synctest.Test(t, testInstallationRefusalAndRetirement)
}

func testInstallationRefusalAndRetirement(t *testing.T) {
	ctx := testContext(t)
	host := testHost(t, framehost.Config{})
	input, _ := framehost.NewContract[string]("test.provider", "1")
	output, _ := framehost.NewContract[string]("test.consumer", "1")
	testcheck.NoError(t, host.Register(input, output))
	var providerID, consumerID string
	providerPlugin := installNative(t, host, "provider", framehost.Unit{
		Declaration: framehost.UnitDeclaration{
			ID: "main", Profile: framehost.NativeGo,
			Exports: []framehost.ExportDeclaration{{Name: "input", Contract: input.Ref()}},
		},
		Setup: func(_ context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
			providerID = setup.InstanceID()
			return []framehost.ExportValue{framehost.Export("input", input).Value("provider")}, nil
		},
	})
	provider := source("provider", providerPlugin, "main", "input", input.Ref())
	const resource = "consumer connection"
	var connection frame.ResourceHandle
	t.Cleanup(func() {
		if connection.Valid() {
			_ = connection.ConfirmReleased(nil)
		}
	})
	consumer := installNative(t, host, "consumer", framehost.Unit{
		Declaration: framehost.UnitDeclaration{
			ID: "main", Profile: framehost.NativeGo,
			Imports: []framehost.ImportDeclaration{{Slot: "input", Contract: input.Ref()}},
			Exports: []framehost.ExportDeclaration{{Name: "output", Contract: output.Ref()}},
		},
		Setup: func(_ context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
			consumerID = setup.InstanceID()
			value, err := framehost.Required("input", input).Get(setup)
			if err != nil {
				return nil, err
			}
			connection, err = setup.Own(frame.Resource{
				Name: resource,
				Close: func(context.Context) (frame.ReleaseState, error) {
					return frame.ResourceUnconfirmed, nil
				},
			})
			return []framehost.ExportValue{framehost.Export("output", output).Value(value)}, err
		},
	})
	root := source("consumer", consumer, "main", "output", output.Ref())
	plan, err := host.Plan(ctx, root)
	testcheck.NoError(t, err)
	owner, scope := ownerAndScope(t, host)
	use, err := host.Acquire(ctx, plan, framehost.UseConfig{Owner: owner, Scope: scope})
	testcheck.NoError(t, err)
	refused := host.Uninstall(ctx, provider.InstallationID)
	conflict, found := errors.AsType[*framehost.InstallationUseConflict](refused)
	if !found || !errors.Is(refused, framehost.ErrInUse) || framehost.InstallationConclusion(refused) != framehost.NotCommitted {
		t.Fatalf("expected refusal with original Use evidence, got %v", refused)
	}
	if conflict.UseID() != use.ID() || conflict.Dependency() != provider.ReleaseRef {
		t.Fatalf("refusal lost its original dependency: %v", refused)
	}
	binding := conflict.Binding()
	binding.Roots[0] = framehost.ExportRef{}
	if conflict.Binding().Roots[0] != root {
		t.Fatal("editing a diagnostic projection changed the captured binding")
	}
	observe := func(id string) framehost.InstanceObservation {
		t.Helper()
		for _, observation := range host.Observations() {
			if observation.ID == id {
				return observation
			}
		}
		t.Fatalf("lost original instance %s", id)
		return framehost.InstanceObservation{}
	}
	if observation := observe(consumerID); !slices.Equal(observation.Uses, []string{use.ID()}) {
		t.Fatalf("consumer lost its original Use: %+v", observation)
	}
	testcheck.NoError(t, host.Retire(ctx, provider.InstallationID))
	_, err = use.Close(ctx)
	testcheck.NoError(t, err)
	synctest.Wait()
	held := observe(providerID)
	if held.State != framehost.Draining || held.Close != nil || !slices.Equal(held.ConsumerInstances, []string{consumerID}) {
		t.Fatalf("provider lost the consumer that still holds it: %+v", held)
	}
	expected, ok := host.Installation(provider.InstallationID)
	if !ok {
		t.Fatal("retirement removed the installation")
	}
	config := framehost.InstallationConfig{ID: expected.ID, Plugin: providerPlugin, Configuration: expected.Configuration, Enabled: expected.Enabled}
	if retiring, err := host.Update(ctx, expected, config); err != nil || len(retiring) != 0 {
		t.Fatalf("no-op claimed original retirements: %v, %v", retiring, err)
	}
	config.Configuration = []byte("new configuration")
	retiring, err := host.Update(ctx, expected, config)
	want := []string{providerID, consumerID}
	slices.Sort(want)
	if err != nil || !slices.Equal(retiring, want) {
		t.Fatalf("committed update lost its original retirements: %v, %v", retiring, err)
	}
	synctest.Wait()
	waiting := observe(consumerID)
	if waiting.State != framehost.Closing || waiting.Close == nil || waiting.Close.Released ||
		!slices.Equal(waiting.Close.Pending, []string{resource}) || observe(consumerID).Close.ID != waiting.Close.ID {
		t.Fatalf("consumer lost its original exit evidence: %+v", waiting)
	}
	testcheck.NoError(t, connection.ConfirmReleased(nil))
	for _, id := range retiring {
		testcheck.NoError(t, host.WaitInstanceRetired(ctx, id))
	}
	if conflict.Dependency() != provider.ReleaseRef || conflict.Binding().Roots[0] != root {
		t.Fatal("provider retirement rewrote an earlier refusal")
	}
}
