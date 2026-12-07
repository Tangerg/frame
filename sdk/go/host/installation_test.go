package host_test

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	"github.com/Tangerg/frame/sdk/go/sqlite"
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
					testcheck.ErrorIs(t, apply(t.Context()), nil, "new request could not apply its own transition")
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
	testcheck.ErrorIs(t, err, nil, "another installation could not reuse the original definition")
	_, err = h.Install(t.Context(), framehost.InstallationConfig{ID: "third", Plugin: replacement})
	testcheck.ErrorIs(t, err, frame.ErrContractMismatch, "another implementation claimed the original release")
	_, err = h.Update(t.Context(), first, framehost.InstallationConfig{ID: first.ID, Plugin: replacement, Enabled: true})
	testcheck.ErrorIs(t, err, frame.ErrContractMismatch, "an update accepted a different definition as a no-op")
	store.setRecords(first, second)
	testcheck.ErrorIs(t, h.Restore(t.Context(), []*framehost.Plugin{original, replacement}), frame.ErrContractMismatch, "restoration selected between two definitions of one release")
	testcheck.ErrorIs(t, h.Restore(t.Context(), []*framehost.Plugin{replacement}), frame.ErrContractMismatch, "restoration replaced the original code under the same release")
	testcheck.ErrorIs(t, h.Restore(t.Context(), []*framehost.Plugin{original, &alias}), nil, "restoration refused copies of the original definition")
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
		_, err = h.Install(t.Context(), framehost.InstallationConfig{ID: "reinstalled", Plugin: original})
		testcheck.ErrorIs(t, err, nil, "the original definition could not be reinstalled")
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
	testcheck.Equal(t, conflict.Binding().Roots[0], root, "editing a diagnostic projection changed the captured binding")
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
	other, err := host.Acquire(ctx, plan, framehost.UseConfig{Owner: owner, Scope: scope})
	testcheck.NoError(t, err)
	_, err = use.Close(ctx)
	testcheck.NoError(t, err)
	refused = host.Uninstall(ctx, provider.InstallationID)
	if remaining, ok := errors.AsType[*framehost.InstallationUseConflict](refused); !ok || remaining.UseID() != other.ID() || remaining.Dependency() != provider.ReleaseRef {
		t.Fatalf("closing one Use lost its remaining transitive holder: %v", refused)
	}
	testcheck.NoError(t, host.Retire(ctx, provider.InstallationID))
	_, err = other.Close(ctx)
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

func TestRestorationCannotRollBackCommittedConfiguration(t *testing.T) {
	store, err := sqlite.Open(t.Context(), sqlite.Config{Path: filepath.Join(t.TempDir(), "restoration.db"), Admission: framehost.NewAdmission()})
	testcheck.NoError(t, err)
	t.Cleanup(func() { testcheck.Check(t, store.Close()) })
	host := testHost(t, framehost.Config{Authority: store})
	output, err := framehost.NewContract[string]("restored.output", "1")
	testcheck.NoError(t, err)
	testcheck.NoError(t, host.Register(output))
	prepared := make(chan []byte, 1)
	plugin, err := framehost.Define(framehost.Definition{Revision: value.Hash([]byte("restoration-original-authority")), Units: []framehost.Unit{{
		Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo, Exports: []framehost.ExportDeclaration{{Name: "result", Contract: output.Ref()}}},
		Setup: func(_ context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
			configuration := setup.Configuration()
			prepared <- configuration
			return []framehost.ExportValue{framehost.Export("result", output).Value(string(configuration))}, nil
		},
	}}})
	testcheck.NoError(t, err)
	installed, err := host.Install(t.Context(), framehost.InstallationConfig{ID: "worker", Plugin: plugin, Configuration: []byte("original"), Enabled: true})
	testcheck.NoError(t, err)
	previous, err := store.Installations(t.Context())
	testcheck.NoError(t, err)
	updated := []byte("committed update")
	testcheck.NoError(t, host.Replace(t.Context(), "worker", plugin, updated))
	if len(previous) != 1 || !bytes.Equal(previous[0].Configuration, []byte("original")) {
		t.Fatalf("previous read did not retain the superseded configuration: %+v", previous)
	}
	testcheck.ErrorIs(t, store.ConfirmRestoredInstallations(t.Context()), frame.ErrInvalid, "confirmation outside the original restoration")
	testcheck.NoError(t, host.Restore(t.Context(), []*framehost.Plugin{plugin}))
	if refs := host.DeclaredExports(output.Ref()); !slices.Equal(refs, []framehost.ExportRef{installed.Unit("main").Export("result", output.Ref())}) {
		t.Fatalf("restored declarations lost their provider: %+v", refs)
	}
	_, err = host.ActivateUnit(t.Context(), "", installed.Unit("main"))
	testcheck.NoError(t, err)
	if actual := <-prepared; !bytes.Equal(actual, updated) {
		t.Errorf("restoration executed a superseded configuration: prepared=%q committed=%q", actual, updated)
	}
	current, found := host.Installation("worker")
	durable, err := store.Installations(t.Context())
	testcheck.NoError(t, err)
	if !found || len(durable) != 1 || !bytes.Equal(current.Configuration, durable[0].Configuration) {
		t.Fatalf("restoration advanced a competing installation record: host=%q durable=%+v", current.Configuration, durable)
	}
}

func TestRestorationReadAndConfirmationShareInstallationAdmission(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := newRestorationStore()
		host := testHost(t, framehost.Config{Authority: installationAuthority(store)})
		plugin := installNative(t, host, "worker")
		reading, resume := make(chan struct{}), make(chan struct{})
		resumeRead := sync.OnceFunc(func() { close(resume) })
		defer resumeRead()
		store.read = func(context.Context) error {
			if _, found := host.Installation("worker"); !found {
				t.Error("authority read lost the current installation")
			}
			close(reading)
			<-resume
			return nil
		}
		confirming, finish := make(chan struct{}), make(chan struct{})
		finishConfirmation := sync.OnceFunc(func() { close(finish) })
		defer finishConfirmation()
		store.confirm = func(context.Context) error {
			close(confirming)
			<-finish
			return nil
		}
		restored := make(chan error, 1)
		go func() { restored <- host.Restore(t.Context(), []*framehost.Plugin{plugin}) }()
		<-reading
		updated := []byte("committed after restoration")
		changed := make(chan error, 1)
		go func() { changed <- host.Replace(t.Context(), "worker", plugin, updated) }()
		synctest.Wait()
		select {
		case err := <-changed:
			t.Fatalf("installation mutation bypassed restoration admission: %v", err)
		default:
		}
		resumeRead()
		<-confirming
		synctest.Wait()
		select {
		case err := <-changed:
			t.Fatalf("installation mutation bypassed restoration confirmation: %v", err)
		default:
		}
		finishConfirmation()
		testcheck.NoError(t, <-restored)
		testcheck.NoError(t, <-changed)
		store.read = nil
		records, err := store.Installations(t.Context())
		current, found := host.Installation("worker")
		if err != nil || len(records) != 1 || !found || !bytes.Equal(current.Configuration, updated) || !bytes.Equal(records[0].Configuration, updated) {
			t.Fatalf("restoration overwrote the later commit: host=%+v durable=%+v error=%v", current, records, err)
		}
	})
}

func TestHostCloseJoinsOriginalRestorationRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := newRestorationStore()
		host := testHost(t, framehost.Config{Authority: installationAuthority(store)})
		plugin := installNative(t, host, "worker")
		committed, _ := host.Installation("worker")
		committed.Configuration = []byte("unprojected committed configuration")
		store.setRecords(committed)
		reading, resume := make(chan context.Context, 1), make(chan struct{})
		resumeRead := sync.OnceFunc(func() { close(resume) })
		defer resumeRead()
		store.read = func(ctx context.Context) error {
			reading <- ctx
			<-resume
			return nil
		}
		restored := make(chan error, 1)
		go func() { restored <- host.Restore(t.Context(), []*framehost.Plugin{plugin}) }()
		original := <-reading
		canceled, cancel := context.WithCancel(t.Context())
		cancel()
		outcome, err := host.Close(canceled)
		synctest.Wait()
		if outcome.Released || outcome.ActiveWork != 1 || !errors.Is(err, context.Canceled) {
			t.Fatalf("blocked original read was reported released: %+v %v", outcome, err)
		}
		if !errors.Is(frame.ContextError(original), frame.ErrClosed) {
			t.Fatal("Host close did not cancel the original restoration read")
		}
		resumeRead()
		testcheck.ErrorIs(t, <-restored, frame.ErrClosed, "restoration projected after Host close")
		if current, _ := host.Installation("worker"); len(current.Configuration) != 0 {
			t.Fatalf("closed Host accepted a late authority read: %+v", current)
		}
		if outcome, err := host.Close(t.Context()); !outcome.Released || outcome.ActiveWork != 0 || err != nil {
			t.Fatalf("completed original read remained active: %+v %v", outcome, err)
		}
	})
}

func TestHostCloseJoinsOriginalRestorationConfirmation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := newRestorationStore()
		host := testHost(t, framehost.Config{Authority: installationAuthority(store)})
		plugin := installNative(t, host, "worker")
		record, _ := host.Installation("worker")
		record.Configuration = []byte("projected before confirmation")
		store.setRecords(record)
		confirming, resume := make(chan struct{}), make(chan struct{})
		finishConfirmation := sync.OnceFunc(func() { close(resume) })
		defer finishConfirmation()
		store.confirm = func(context.Context) error {
			close(confirming)
			<-resume
			return nil
		}
		restored := make(chan error, 1)
		go func() { restored <- host.Restore(t.Context(), []*framehost.Plugin{plugin}) }()
		<-confirming
		canceled, cancel := context.WithCancel(t.Context())
		cancel()
		outcome, err := host.Close(canceled)
		if outcome.Released || outcome.ActiveWork != 1 || !errors.Is(err, context.Canceled) {
			t.Fatalf("blocked confirmation was reported released: %+v %v", outcome, err)
		}
		finishConfirmation()
		testcheck.NoError(t, <-restored)
		if outcome, err := host.Close(t.Context()); !outcome.Released || err != nil {
			t.Fatalf("completed confirmation remained active: %+v %v", outcome, err)
		}
	})
}

func TestRestorationReadFailurePreservesRecoveryAndCancellation(t *testing.T) {
	failure := errors.New("test: committed installations unavailable")
	for _, test := range []struct {
		name     string
		cancel   bool
		readErr  error
		recovery bool
	}{
		{name: "storage failure", readErr: failure, recovery: true},
		{name: "request cancellation", cancel: true, readErr: context.Canceled},
		{name: "cancellation after successful read", cancel: true},
		{name: "cancellation with storage failure", cancel: true, readErr: errors.Join(context.Canceled, failure), recovery: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			store := newRestorationStore()
			host := testHost(t, framehost.Config{Authority: installationAuthority(store)})
			plugin := installNative(t, host, "worker")
			record, _ := host.Installation("worker")
			record.Configuration = []byte("durable recovery target")
			store.setRecords(record)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			store.read = func(context.Context) error {
				if test.cancel {
					cancel()
				}
				return test.readErr
			}
			err := host.Restore(ctx, []*framehost.Plugin{plugin})
			if err == nil || test.readErr != nil && !errors.Is(err, test.readErr) || test.cancel && !errors.Is(err, context.Canceled) {
				t.Fatalf("restoration lost the original read failure: %v", err)
			}
			if recovery := host.Admission().RecoveryError(); errors.Is(recovery, framehost.ErrRecoveryRequired) != test.recovery {
				t.Errorf("read failure established the wrong barrier: %v", recovery)
			}
			if current, _ := host.Installation("worker"); len(current.Configuration) != 0 {
				t.Fatalf("failed restoration partially published: %+v", current)
			}
			testcheck.Equal(t, store.confirmed, 0, "failed restoration confirmed records it never projected")
		})
	}
}

func TestRestorationConfirmsItsProjectionToTheAuthority(t *testing.T) {
	store := newRestorationStore()
	host := testHost(t, framehost.Config{Authority: installationAuthority(store)})
	plugin := installNative(t, host, "worker")
	var confirmation context.Context
	store.confirm = func(ctx context.Context) error {
		confirmation = ctx
		if err := host.Admission().CheckMaintenance(ctx); err != nil {
			return err
		}
		if err := host.Admission().CheckAdmitted(ctx); !errors.Is(err, frame.ErrInvalid) {
			t.Errorf("maintenance authorized an unrelated mutation: %v", err)
		}
		return nil
	}
	testcheck.NoError(t, host.Restore(t.Context(), []*framehost.Plugin{plugin}))
	testcheck.ErrorIs(t, host.Admission().CheckMaintenance(confirmation), frame.ErrInvalid, "confirmation kept its maintenance admission")
	if store.confirmed != 1 {
		t.Fatalf("restoration confirmed its projection %d times", store.confirmed)
	}
}

func TestInterruptedRestorationReadFencesOriginalAdmission(t *testing.T) {
	failure := errors.New("test: interrupted installation read")
	store := newRestorationStore()
	host := testHost(t, framehost.Config{Authority: installationAuthority(store)})
	plugin := installNative(t, host, "worker")
	store.read = func(context.Context) error { panic(failure) }
	done := make(chan any, 1)
	go func() {
		defer func() { done <- recover() }()
		err := host.Restore(t.Context(), []*framehost.Plugin{plugin})
		t.Errorf("original storage interruption returned normally: %v", err)
	}()
	if recovered := <-done; recovered != failure {
		t.Fatalf("original read interruption changed: %v", recovered)
	}
	testcheck.ErrorIs(t, host.Admission().Admit(t.Context(), func(context.Context) error {
		t.Error("interrupted restoration left normal admission open")
		return nil
	}), framehost.ErrRecoveryRequired, "original admission was not fenced")
	if outcome, err := host.Close(t.Context()); !outcome.Released || outcome.ActiveWork != 0 || err != nil {
		t.Fatalf("interrupted original read stranded Host work: %+v %v", outcome, err)
	}
}

func TestRestorationRequiresOriginalExecutionExitProof(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := newRestorationStore()
		host := testHost(t, framehost.Config{Authority: installationAuthority(store)})
		var execution frame.ResourceHandle
		plugin := installNative(t, host, "worker", framehost.Unit{
			Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo},
			Setup: func(_ context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
				var err error
				execution, err = setup.Own(frame.Resource{Name: "original execution", Close: func(context.Context) (frame.ReleaseState, error) {
					return frame.ResourceUnconfirmed, nil
				}})
				return nil, err
			},
		})
		root := framehost.UnitRef{InstallationID: "worker", Release: plugin.Revision(), UnitID: "main"}
		_, err := host.ActivateUnit(t.Context(), "", root)
		testcheck.NoError(t, err)
		testcheck.NoError(t, host.Retire(t.Context(), "worker"))
		synctest.Wait()
		var reads int
		store.read = func(context.Context) error { reads++; return nil }
		if err := host.Restore(t.Context(), []*framehost.Plugin{plugin}); !errors.Is(err, framehost.ErrInUse) || reads != 0 {
			t.Fatalf("restoration read past an unconfirmed original exit: reads=%d error=%v", reads, err)
		}
		testcheck.NoError(t, execution.ConfirmReleased(nil))
		testcheck.NoError(t, host.WaitRetired(t.Context(), "worker"))
		if err := host.Restore(t.Context(), []*framehost.Plugin{plugin}); err != nil || reads != 1 || len(host.Observations()) != 0 {
			t.Fatalf("original proof did not permit resource-free restoration: reads=%d error=%v", reads, err)
		}
	})
}

func TestVolatileHostHasNoInstallationRestorationAuthority(t *testing.T) {
	host := testHost(t, framehost.Config{})
	testcheck.ErrorIs(t, host.Restore(t.Context(), nil), frame.ErrInvalid, "volatile Host accepted installation restoration")
}

type restorationStore struct {
	mu        sync.Mutex
	records   map[framehost.InstallationID]framehost.InstallationRecord
	read      func(context.Context) error
	confirm   func(context.Context) error
	confirmed int
}

func newRestorationStore(records ...framehost.InstallationRecord) *restorationStore {
	store := new(restorationStore)
	store.setRecords(records...)
	return store
}

func (s *restorationStore) setRecords(records ...framehost.InstallationRecord) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.records = make(map[framehost.InstallationID]framehost.InstallationRecord, len(records))
	for _, record := range records {
		s.records[record.ID] = record.Clone()
	}
}

func (s *restorationStore) CommitInstallation(ctx context.Context, change framehost.InstallationChange) (framehost.CommitState, error) {
	if err := frame.ContextError(ctx); err != nil {
		return framehost.NotCommitted, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if change.After != nil {
		s.records[change.After.ID] = change.After.Clone()
	} else {
		delete(s.records, change.Before.ID)
	}
	return framehost.Committed, nil
}

func (*restorationStore) ConfirmInstallation(context.Context, framehost.InstallationID) error {
	return nil
}

func (s *restorationStore) ConfirmRestoredInstallations(ctx context.Context) error {
	if s.confirm != nil {
		if err := s.confirm(ctx); err != nil {
			return err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.confirmed++
	return nil
}

func (s *restorationStore) Installations(ctx context.Context) ([]framehost.InstallationRecord, error) {
	if s.read != nil {
		if err := s.read(ctx); err != nil {
			return nil, err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	records := make([]framehost.InstallationRecord, 0, len(s.records))
	for _, record := range s.records {
		records = append(records, record.Clone())
	}
	return records, nil
}

type interruptedInstallationStore struct {
	committed *framehost.InstallationRecord
	commit    func()
	confirm   func()
}

func (s *interruptedInstallationStore) CommitInstallation(_ context.Context, change framehost.InstallationChange) (framehost.CommitState, error) {
	s.committed = nil
	if change.After != nil {
		record := change.After.Clone()
		s.committed = &record
	}
	if s.commit != nil {
		s.commit()
	}
	return framehost.Committed, nil
}

func (*interruptedInstallationStore) ConfirmRestoredInstallations(context.Context) error { return nil }

func (s *interruptedInstallationStore) ConfirmInstallation(context.Context, framehost.InstallationID) error {
	if s.confirm != nil {
		s.confirm()
	}
	return nil
}

func (s *interruptedInstallationStore) Installations(context.Context) ([]framehost.InstallationRecord, error) {
	if s.committed == nil {
		return nil, nil
	}
	return []framehost.InstallationRecord{s.committed.Clone()}, nil
}

func TestCommittedWithdrawalRetiresBeforeStorageConfirmation(t *testing.T) {
	for _, pending := range []bool{false, true} {
		phase := "ready"
		if pending {
			phase = "preparing"
		}
		for _, operation := range []struct {
			name   string
			change func(context.Context, framehost.Host, *framehost.Plugin) error
		}{
			{"disable", func(ctx context.Context, host framehost.Host, _ *framehost.Plugin) error {
				return host.Disable(ctx, "worker")
			}},
			{"replace", func(ctx context.Context, host framehost.Host, plugin *framehost.Plugin) error {
				return host.Replace(ctx, "worker", plugin, []byte("next configuration"))
			}},
			{"update", func(ctx context.Context, host framehost.Host, plugin *framehost.Plugin) error {
				original, _ := host.Installation("worker")
				_, err := host.Update(ctx, original, framehost.InstallationConfig{ID: "worker", Plugin: plugin, Configuration: []byte("next configuration"), Enabled: true})
				return err
			}},
			{"uninstall", func(ctx context.Context, host framehost.Host, _ *framehost.Plugin) error {
				return host.Uninstall(ctx, "worker")
			}},
		} {
			t.Run(phase+"/"+operation.name, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					storage := &interruptedInstallationStore{}
					host := testHost(t, framehost.Config{Authority: installationAuthority(storage)})
					entered := make(chan struct{})
					var cleanups atomic.Int32
					plugin := installNative(t, host, "worker", framehost.Unit{
						Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo},
						Setup: func(ctx context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
							if _, err := setup.Cleanup("original resource", func() error { cleanups.Add(1); return nil }); err != nil {
								return nil, err
							}
							close(entered)
							if pending {
								<-ctx.Done()
								return nil, frame.ContextError(ctx)
							}
							return nil, nil
						},
					})
					activated := make(chan error, 1)
					go func() {
						_, err := host.ActivateUnit(t.Context(), "", framehost.UnitRef{InstallationID: "worker", Release: plugin.Revision(), UnitID: "main"})
						activated <- err
					}()
					<-entered
					if !pending {
						testcheck.NoError(t, <-activated)
					}
					confirming, confirm := make(chan struct{}), make(chan struct{})
					storage.confirm = func() { close(confirming); <-confirm }
					changed := make(chan error, 1)
					go func() { changed <- operation.change(t.Context(), host, plugin) }()
					<-confirming
					synctest.Wait()
					if cleanups.Load() != 1 || len(host.Observations()) != 0 {
						t.Errorf("committed withdrawal left retirement behind storage confirmation: cleanups=%d observations=%+v", cleanups.Load(), host.Observations())
					}
					close(confirm)
					testcheck.ErrorIs(t, <-changed, nil, "original committed transition did not confirm")
					if pending {
						testcheck.Error(t, <-activated, "withdrawn preparation published readiness")
					}
					if err := host.WaitRetired(t.Context(), "worker"); err != nil || cleanups.Load() != 1 {
						t.Fatalf("original retirement was replaced or repeated: cleanups=%d error=%v", cleanups.Load(), err)
					}
				})
			})
		}
	}
}

func TestCommittedWithdrawalDrainsUsesDuringStorageConfirmation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		storage := &interruptedInstallationStore{}
		host := testHost(t, framehost.Config{Authority: installationAuthority(storage)})
		root, cleanups := installCleanupProbe(t, host, "worker", "original resource")
		owner, scope := ownerAndScope(t, host)
		use, err := host.AcquireUnit(t.Context(), "", root, framehost.UseConfig{Owner: owner, Scope: scope})
		testcheck.NoError(t, err)
		confirming, confirm := make(chan struct{}), make(chan struct{})
		storage.confirm = func() { close(confirming); <-confirm }
		changed := make(chan error, 1)
		go func() { changed <- host.Disable(t.Context(), "worker") }()
		<-confirming
		synctest.Wait()
		work, err := use.Enter(t.Context())
		if err != nil {
			close(confirm)
			<-changed
			t.Fatalf("withdrawal revoked a draining Use: %v", err)
		}
		type closeResult struct {
			outcome frame.CloseOutcome
			err     error
		}
		closed := make(chan closeResult, 1)
		go func() { outcome, err := use.Close(t.Context()); closed <- closeResult{outcome, err} }()
		synctest.Wait()
		if cleanups.Load() != 0 {
			t.Errorf("withdrawal released an active borrow: cleanups=%d", cleanups.Load())
		}
		work.Finish()
		result := <-closed
		synctest.Wait()
		if !result.outcome.Released || result.err != nil || cleanups.Load() != 1 {
			t.Errorf("drained Use did not finish its original retirement during confirmation: cleanups=%d outcome=%+v error=%v", cleanups.Load(), result.outcome, result.err)
		}
		close(confirm)
		testcheck.NoError(t, <-changed)
		if err := host.WaitRetired(t.Context(), "worker"); err != nil || cleanups.Load() != 1 {
			t.Fatalf("confirmation repeated the original retirement: cleanups=%d error=%v", cleanups.Load(), err)
		}
	})
}

func TestCommittedWithdrawalRetainsOriginalExitProof(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		storage := &interruptedInstallationStore{}
		host := testHost(t, framehost.Config{Authority: installationAuthority(storage)})
		var preparations, cleanups atomic.Int32
		var original frame.ResourceHandle
		var originalLifetime frame.Lifetime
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
				if generation == 1 {
					original, originalLifetime = resource, setup.Lifetime()
				}
				return nil, err
			},
		})
		root := framehost.UnitRef{InstallationID: "worker", Release: plugin.Revision(), UnitID: "main"}
		_, err := host.ActivateUnit(t.Context(), "", root)
		testcheck.NoError(t, err)
		confirming, confirm := make(chan struct{}), make(chan struct{})
		storage.confirm = func() { close(confirming); <-confirm }
		changed := make(chan error, 1)
		go func() { changed <- host.Disable(t.Context(), "worker") }()
		<-confirming
		synctest.Wait()
		if outcome, closing := originalLifetime.CloseOutcome(); !closing || outcome.Released || cleanups.Load() != 1 {
			t.Errorf("withdrawal did not retain the original unconfirmed exit: closing=%t cleanups=%d outcome=%+v", closing, cleanups.Load(), outcome)
		}
		close(confirm)
		testcheck.NoError(t, <-changed)
		storage.confirm = nil
		testcheck.NoError(t, host.Enable(t.Context(), "worker"))
		if _, err := host.ActivateUnit(t.Context(), "", root); !errors.Is(err, framehost.ErrInUse) || preparations.Load() != 1 {
			t.Errorf("confirmation substituted for original exit proof: preparations=%d error=%v", preparations.Load(), err)
		}
		testcheck.NoError(t, original.ConfirmReleased(nil))
		testcheck.NoError(t, host.WaitRetired(t.Context(), "worker"))
		if _, err := host.ActivateUnit(t.Context(), "", root); err != nil || preparations.Load() != 2 {
			t.Fatalf("late original proof did not admit fresh preparation: preparations=%d error=%v", preparations.Load(), err)
		}
		testcheck.NoError(t, host.Retire(t.Context(), "worker"))
		if err := host.WaitRetired(t.Context(), "worker"); err != nil || cleanups.Load() != 2 {
			t.Fatalf("late proof replaced or repeated original cleanup: cleanups=%d error=%v", cleanups.Load(), err)
		}
	})
}

func TestInterruptedInstallationWriteRequiresRecovery(t *testing.T) {
	cause := errors.New("installation storage interrupted")
	for _, operation := range []string{"install", "disable", "uninstall"} {
		for _, phase := range []string{"commit", "confirm"} {
			t.Run(operation+"/"+phase, func(t *testing.T) {
				ctx := testContext(t)
				store := &interruptedInstallationStore{}
				host := testHost(t, framehost.Config{Authority: installationAuthority(store)})
				prepared := make(chan string, 1)
				var cleanups atomic.Int32
				plugin, err := framehost.Define(framehost.Definition{
					Revision: value.Hash([]byte("interrupted-installation")),
					Units: []framehost.Unit{{
						Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo},
						Setup: func(_ context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
							prepared <- setup.InstanceID()
							_, err := setup.Cleanup("original resource", func() error { cleanups.Add(1); return nil })
							return nil, err
						},
					}},
				})
				testcheck.NoError(t, err)
				apply := func() error {
					_, err := host.Install(ctx, framehost.InstallationConfig{ID: "worker", Plugin: plugin, Enabled: true})
					return err
				}
				var instanceID string
				if operation != "install" {
					testcheck.NoError(t, apply())
					root := framehost.UnitRef{InstallationID: "worker", Release: plugin.Revision(), UnitID: "main"}
					_, err := host.ActivateUnit(ctx, "", root)
					testcheck.NoError(t, err)
					instanceID = <-prepared
					if operation == "disable" {
						apply = func() error { return host.Disable(ctx, "worker") }
					} else {
						apply = func() error { return host.Uninstall(ctx, "worker") }
					}
				}
				if phase == "commit" {
					store.commit = func() { panic(cause) }
				} else {
					store.confirm = func() { panic(cause) }
				}
				done := make(chan any, 1)
				go func() {
					defer func() { done <- recover() }()
					if err := apply(); err != nil {
						t.Errorf("interruption became a normal error: %v", err)
					}
					t.Error("interrupted storage returned normally")
				}()
				recovered := testcheck.Await(t, ctx, done, "done")
				if recovered != cause {
					t.Fatalf("original interruption changed: %v", recovered)
				}
				if operation == "uninstall" && store.committed != nil || operation != "uninstall" && (store.committed == nil || store.committed.Enabled != (operation == "install")) {
					t.Fatalf("original committed record was lost: %+v", store.committed)
				}
				testcheck.ErrorIs(t, host.Admission().RecoveryError(), framehost.ErrRecoveryRequired, "interrupted installation left admission open")
				admitted := false
				err = host.Admission().Admit(ctx, func(context.Context) error { admitted = true; return nil })
				if admitted || !errors.Is(err, framehost.ErrRecoveryRequired) {
					t.Fatalf("new work passed the recovery barrier: admitted=%t, error=%v", admitted, err)
				}
				if operation == "install" {
					return
				}
				if phase == "confirm" {
					testcheck.ErrorIs(t, host.WaitInstanceRetired(ctx, instanceID), nil, "confirmation interruption stranded accepted retirement")
					testcheck.Equal(t, cleanups.Load(), 1, "accepted retirement lost its original cleanup")
					return
				}
				observations := host.Observations()
				if len(observations) != 1 || observations[0].ID != instanceID || observations[0].State != framehost.Ready || cleanups.Load() != 0 {
					t.Fatalf("unknown commit retired an unconfirmed transition: cleanups=%d, observations=%+v", cleanups.Load(), observations)
				}
			})
		}
	}
}

func TestInterruptedEnableRecoversOriginalTransition(t *testing.T) {
	store := &interruptedInstallationStore{}
	host := testHost(t, framehost.Config{Authority: installationAuthority(store)})
	var prepared atomic.Int64
	plugin := installNative(t, host, "provider", framehost.Unit{
		Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo},
		Setup: func(context.Context, framehost.Setup) ([]framehost.ExportValue, error) {
			prepared.Add(1)
			return nil, nil
		},
	})
	testcheck.NoError(t, host.Disable(t.Context(), "provider"))
	store.commit = func() { panic("original enable interrupted") }
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer func() { _ = recover() }()
		_ = host.Enable(t.Context(), "provider")
		t.Error("interrupted enable returned")
	}()
	<-done
	store.commit = nil
	testcheck.NoError(t, host.Admission().Recover(t.Context(), func(context.Context) error { return nil }))
	testcheck.ErrorIs(t, host.Disable(t.Context(), "provider"), framehost.ErrRecoveryRequired, "another operation replaced the original unresolved enable")
	records, err := store.Installations(t.Context())
	if err != nil || len(records) != 1 || !records[0].Enabled {
		t.Fatalf("interrupted enable did not actually commit: %+v, %v", records, err)
	}
	testcheck.NoError(t, host.Restore(t.Context(), []*framehost.Plugin{plugin}))
	testcheck.NoError(t, host.Admission().Recover(t.Context(), func(context.Context) error { return nil }))
	if _, err := host.ActivateUnit(t.Context(), "", records[0].Unit("main")); err != nil || prepared.Load() != 1 {
		t.Fatalf("recovered enable retained the old fence: setups=%d, error=%v", prepared.Load(), err)
	}
}
