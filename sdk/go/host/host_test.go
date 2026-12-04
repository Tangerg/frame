package host_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

func testContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func testHost(t *testing.T, config framehost.Config) framehost.Host {
	t.Helper()
	host, err := framehost.New(context.Background(), config)
	testcheck.NoError(t, err)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		outcome, err := host.Close(ctx)
		if err != nil || !outcome.Released {
			t.Errorf("host close: %+v, %v", outcome, err)
		}
	})
	return host
}

func installNative(t *testing.T, host framehost.Host, id string, units ...framehost.Unit) *framehost.Plugin {
	t.Helper()
	plugin, err := framehost.Define(framehost.Definition{Revision: framevalue.Hash([]byte(id)), Units: units})
	testcheck.NoError(t, err)
	if _, err := host.Install(testContext(t), framehost.InstallationConfig{ID: framehost.InstallationID(id), Plugin: plugin, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	return plugin
}

func source(id string, plugin *framehost.Plugin, unit, name string, contract framehost.ContractRef) framehost.ExportRef {
	return framehost.ExportRef{InstallationID: framehost.InstallationID(id), Release: plugin.Revision(), UnitID: framehost.UnitID(unit), Export: name, Contract: contract}
}

func installCleanupProbe(t *testing.T, host framehost.Host, installation, resource string) (framehost.UnitRef, *atomic.Int64) {
	t.Helper()
	count := new(atomic.Int64)
	unit := framehost.Unit{
		Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo},
		Setup: func(_ context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
			_, err := setup.Cleanup(resource, func() error { count.Add(1); return nil })
			return nil, err
		},
	}
	plugin := installNative(t, host, installation, unit)
	return framehost.UnitRef{InstallationID: framehost.InstallationID(installation), Release: plugin.Revision(), UnitID: unit.Declaration.ID}, count
}

func ownerAndScope(t *testing.T, host framehost.Host) (frame.Lifetime, framehost.ScopeGrant) {
	t.Helper()
	owner := frame.NewLifetime(context.Background())
	t.Cleanup(func() {
		_, err := owner.Close(testContext(t))
		if err != nil {
			t.Error(err)
		}
	})
	scope, err := host.Admission().OpenScope(testContext(t), "test-caller")
	testcheck.NoError(t, err)
	return owner, scope
}

func TestExactSlotsAndFrozenOptionalAbsence(t *testing.T) {
	ctx := testContext(t)
	host := testHost(t, framehost.Config{})
	service, _ := framehost.NewContract[string]("example.text", "1")
	testcheck.NoError(t, host.Register(service))
	makeProvider := func(id, text string) (*framehost.Plugin, framehost.ExportRef) {
		plugin := installNative(t, host, id, framehost.Unit{Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo, Exports: []framehost.ExportDeclaration{{Name: "text", Contract: service.Ref()}}}, Setup: func(context.Context, framehost.Setup) ([]framehost.ExportValue, error) {
			return []framehost.ExportValue{framehost.Export("text", service).Value(text)}, nil
		}})
		return plugin, source(id, plugin, "main", "text", service.Ref())
	}
	_, left := makeProvider("left", "L")
	_, right := makeProvider("right", "R")
	optional, _ := framehost.NewContract[string]("example.optional", "1")
	testcheck.NoError(t, host.Register(optional))
	var setups atomic.Int64
	consumer := installNative(t, host, "consumer", framehost.Unit{Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo, Exports: []framehost.ExportDeclaration{{Name: "text", Contract: service.Ref()}}, Imports: []framehost.ImportDeclaration{{Slot: "left", Contract: service.Ref(), Fixed: []framehost.ExportRef{left}}, {Slot: "right", Contract: service.Ref(), Fixed: []framehost.ExportRef{right}}, {Slot: "optional", Contract: optional.Ref(), Optional: true}}}, Setup: func(_ context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
		setups.Add(1)
		leftValue, err := framehost.Required("left", service).Get(setup)
		if err != nil {
			return nil, err
		}
		rightValue, err := framehost.Required("right", service).Get(setup)
		if err != nil {
			return nil, err
		}
		_, found, err := framehost.Optional("optional", optional).Get(setup)
		if err != nil || found {
			return nil, errors.New("optional binding changed")
		}
		if _, found, err := framehost.Optional("optional", framehost.Contract[string]{}).Get(setup); !errors.Is(err, frame.ErrInvalid) || found {
			return nil, errors.New("optional absence admitted an undeclared contract")
		}
		return []framehost.ExportValue{framehost.Export("text", service).Value(leftValue + rightValue)}, nil
	}})
	root := source("consumer", consumer, "main", "text", service.Ref())
	binding, err := host.Activate(ctx, root)
	testcheck.NoError(t, err)
	installNative(t, host, "late", framehost.Unit{Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo, Exports: []framehost.ExportDeclaration{{Name: "optional", Contract: optional.Ref()}}}, Setup: func(context.Context, framehost.Setup) ([]framehost.ExportValue, error) {
		return []framehost.ExportValue{framehost.Export("optional", optional).Value("late")}, nil
	}})
	again, err := host.Plan(ctx, root)
	testcheck.NoError(t, err)
	snapshot, err := binding.Snapshot()
	testcheck.NoError(t, err)
	before, _ := snapshot.Identity()
	againBinding, err := again.Snapshot()
	testcheck.NoError(t, err)
	after, _ := againBinding.Identity()
	if before != after || setups.Load() != 1 {
		t.Fatalf("active setup was rebound: %s %s %d", before, after, setups.Load())
	}
	owner, scope := ownerAndScope(t, host)
	config := framehost.UseConfig{Owner: owner, Scope: scope}
	if _, err := host.Acquire(ctx, binding, config); !errors.Is(err, framehost.ErrStaleBinding) {
		t.Fatalf("the original absence admitted a newly eligible provider: %v", err)
	}
	use, err := host.Acquire(ctx, again, config)
	testcheck.NoError(t, err)
	testcheck.NoError(t, framehost.BorrowExport(ctx, use, root, func(_ context.Context, value string) error {
		if value != "LR" {
			t.Fatalf("slots mixed: %s", value)
		}
		return nil
	}))
	if _, err := use.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if err := host.Replace(ctx, "consumer", consumer, nil); err != nil {
		t.Fatalf("returned Use.Close still retained installation: %v", err)
	}
}

func TestOptionalImportRefusesMissingSetup(t *testing.T) {
	contract, err := framehost.NewContract[string]("example.optional", "1")
	testcheck.NoError(t, err)
	if _, found, err := framehost.Optional("optional", contract).Get(framehost.Setup{}); !errors.Is(err, frame.ErrInvalid) || found {
		t.Fatalf("missing setup was accepted: found=%v, %v", found, err)
	}
}

func TestPointReadSetMetadataAndWithdrawal(t *testing.T) {
	ctx := testContext(t)
	host := testHost(t, framehost.Config{})
	point, _ := framehost.NewPoint[map[string]string, func() string]("example.formatters", "1")
	testcheck.NoError(t, host.Register(point))
	metadata := map[string]string{"label": "first"}
	var setup framehost.Setup
	plugin := installNative(t, host, "format", framehost.Unit{Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo, Exports: []framehost.ExportDeclaration{{Name: "one", Contract: point.Ref()}}}, Setup: func(_ context.Context, s framehost.Setup) ([]framehost.ExportValue, error) {
		setup = s
		return []framehost.ExportValue{framehost.Offer("one", point).Value(metadata, func() string { return "one" })}, nil
	}})
	if _, err := host.Activate(ctx, source("format", plugin, "main", "one", point.Ref())); err != nil {
		t.Fatal(err)
	}
	metadata["label"] = "mutated"
	snapshot, err := host.Snapshot(ctx, point.Ref())
	testcheck.NoError(t, err)
	candidates, err := framehost.Candidates(snapshot, point)
	testcheck.NoError(t, err)
	if candidates[0].Metadata["label"] != "first" {
		t.Fatal("metadata aliased setup")
	}
	candidates[0].Metadata["label"] = "consumer mutation"
	if fresh, err := framehost.Candidates(snapshot, point); err != nil || fresh[0].Metadata["label"] != "first" {
		t.Fatal("candidate exposes mutable metadata")
	}
	selection, err := framehost.Select(snapshot, point, "first@1", candidates[0])
	testcheck.NoError(t, err)
	plan, err := framehost.Capture(snapshot, selection.Ref())
	testcheck.NoError(t, err)
	owner, scope := ownerAndScope(t, host)
	use, err := host.Acquire(ctx, plan, framehost.UseConfig{Owner: owner, Scope: scope})
	testcheck.NoError(t, err)
	testcheck.NoError(t, host.Withdraw(ctx, candidates[0].ID()))
	if _, err := host.Acquire(ctx, plan, framehost.UseConfig{Owner: owner, Scope: scope}); !errors.Is(err, framehost.ErrStaleBinding) {
		t.Fatalf("old read set accepted: %v", err)
	}
	testcheck.NoError(t, framehost.Borrow(ctx, use, selection, func(_ context.Context, values []func() string) error {
		if values[0]() != "one" {
			t.Fatal("old use value changed")
		}
		return nil
	}))
	dynamic, err := host.Publish(ctx, "publish-2", preparePublication(t, host, setup.InstanceID(), framehost.Offer("dynamic", point).Value(map[string]string{"label": "two"}, func() string { return "two" })))
	testcheck.NoError(t, err)
	if dynamic.Source.Export != "dynamic" {
		t.Fatal("wrong dynamic identity")
	}
	next, _ := host.Snapshot(ctx, point.Ref())
	dynamicCandidates, _ := framehost.Candidates(next, point)
	nextSelection, _ := framehost.Select(next, point, "all@1", dynamicCandidates...)
	nextPlan, err := framehost.Capture(next, nextSelection.Ref())
	testcheck.NoError(t, err)
	if _, err := nextPlan.Snapshot(); err == nil {
		t.Fatal("dynamic contribution gained durable reconstruction")
	}
	if _, err := use.Close(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestLateReadyCannotEscapeScopeFence(t *testing.T) {
	ctx := testContext(t)
	host := testHost(t, framehost.Config{})
	contract, _ := framehost.NewContract[string]("example.late", "1")
	testcheck.NoError(t, host.Register(contract))
	started := make(chan struct{})
	resume := make(chan struct{})
	released := make(chan struct{})
	plugin := installNative(t, host, "late", framehost.Unit{Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo, Exports: []framehost.ExportDeclaration{{Name: "value", Contract: contract.Ref()}}}, Setup: func(_ context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
		if _, err := setup.Cleanup("late resource", func() error { close(released); return nil }); err != nil {
			return nil, err
		}
		close(started)
		<-resume
		return []framehost.ExportValue{framehost.Export("value", contract).Value("too late")}, nil
	}})
	activated := make(chan error, 1)
	go func() {
		_, err := host.Activate(ctx, source("late", plugin, "main", "value", contract.Ref()))
		activated <- err
	}()
	<-started
	testcheck.NoError(t, host.Disable(ctx, "late"))
	close(resume)
	if err := <-activated; err == nil {
		t.Fatal("late ready published after disable")
	}
	select {
	case <-released:
	case <-ctx.Done():
		t.Fatal("late actual resource leaked")
	}
	snapshot, _ := host.Snapshot(ctx, contract.Ref())
	values, _ := snapshot.Candidates(contract.Ref())
	if len(values) != 0 {
		t.Fatal("fenced source remained public")
	}
}

func TestParentCloseRacingChildAcquireLeavesNoReference(t *testing.T) {
	ctx := testContext(t)
	host := testHost(t, framehost.Config{})
	point, _ := framehost.NewPoint[string, string]("example.children", "1")
	testcheck.NoError(t, host.Register(point))
	plugin := installNative(t, host, "child", framehost.Unit{Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo, Exports: []framehost.ExportDeclaration{{Name: "value", Contract: point.Ref()}}}, Setup: func(context.Context, framehost.Setup) ([]framehost.ExportValue, error) {
		return []framehost.ExportValue{framehost.Offer("value", point).Value("metadata", "value")}, nil
	}})
	if _, err := host.Activate(ctx, source("child", plugin, "main", "value", point.Ref())); err != nil {
		t.Fatal(err)
	}
	snapshot, _ := host.Snapshot(ctx, point.Ref())
	candidates, _ := framehost.Candidates(snapshot, point)
	selection, _ := framehost.Select(snapshot, point, "first@1", candidates[0])
	plan, _ := framehost.Capture(snapshot, selection.Ref())
	owner, scope := ownerAndScope(t, host)
	for range 100 {
		parent, err := host.Acquire(ctx, plan, framehost.UseConfig{Owner: owner, Scope: scope})
		testcheck.NoError(t, err)
		var child framehost.Use
		var acquireErr error
		var group sync.WaitGroup
		group.Add(2)
		go func() { defer group.Done(); child, acquireErr = host.AcquireChild(ctx, parent, plan) }()
		go func() { defer group.Done(); _, _ = parent.Close(ctx) }()
		group.Wait()
		if acquireErr != nil && !errors.Is(acquireErr, frame.ErrClosed) {
			t.Fatal(acquireErr)
		}
		if child.Valid() {
			if outcome, err := child.Close(ctx); err != nil || !outcome.Released {
				t.Fatalf("child close: %+v %v", outcome, err)
			}
		}
		if _, err := parent.Close(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if err := host.Replace(ctx, "child", plugin, nil); err != nil {
		t.Fatalf("closed child leaked binding: %v", err)
	}
}

func TestPortablePointHasIndependentMetadataAndValueIdentity(t *testing.T) {
	ctx := testContext(t)
	host := testHost(t, framehost.Config{})
	descriptor := []byte(`{"protocol":"example","methods":["format"]}`)
	valueContract, err := framehost.NewDescriptorContract[func() string]("example.portable.format", "1", descriptor)
	testcheck.NoError(t, err)
	type Metadata struct {
		Priority int `json:"priority"`
	}
	point, err := framehost.NewPortablePoint[Metadata]("example.portable.formatters", "1", []byte(`{"type":"object","properties":{"priority":{"type":"integer"}},"required":["priority"],"additionalProperties":false}`), valueContract)
	testcheck.NoError(t, err)
	if point.Ref().Digest == valueContract.Ref().Digest || point.ValueContract() != valueContract.Ref() {
		t.Fatal("point relabelled callable contract")
	}
	testcheck.NoError(t, host.Register(valueContract, point))
	metadata, _ := framevalue.ParseJSON([]byte(`{"priority":2}`))
	plugin := installNative(t, host, "portable", framehost.Unit{Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo, Exports: []framehost.ExportDeclaration{{Name: "format", Contract: point.Ref()}}}, Setup: func(_ context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
		actual, err := setup.ValueContract(point.Ref())
		if err != nil || actual != valueContract.Ref() {
			return nil, errors.New("wrong value contract")
		}
		return []framehost.ExportValue{{Name: "format", Contract: point.Ref(), Metadata: metadata, Value: func() string { return "ok" }}}, nil
	}})
	if _, err := host.Activate(ctx, source("portable", plugin, "main", "format", point.Ref())); err != nil {
		t.Fatal(err)
	}
	snapshot, _ := host.Snapshot(ctx, point.Ref())
	candidates, err := framehost.Candidates(snapshot, point)
	testcheck.NoError(t, err)
	if candidates[0].Metadata.Priority != 2 {
		t.Fatal("portable metadata not decoded through original schema")
	}
	if _, err := host.PrepareMetadata(point.Ref(), []byte(`{"priority":"2"}`)); err == nil {
		t.Fatal("metadata schema ignored")
	}
}

func TestReleaseDeclarationsAreImmutableAcrossInstallationTransitions(t *testing.T) {
	h := testHost(t, framehost.Config{})
	plugin := installNative(t, h, "original")
	before, _ := h.Installation("original")
	changed, err := framehost.Define(framehost.Definition{Revision: plugin.Revision(), Units: []framehost.Unit{{Declaration: framehost.UnitDeclaration{ID: "new", Profile: framehost.NativeGo}, Setup: func(context.Context, framehost.Setup) ([]framehost.ExportValue, error) { return nil, nil }}}})
	testcheck.NoError(t, err)
	_, updateErr := h.Update(t.Context(), before, framehost.InstallationConfig{ID: before.ID, Plugin: changed, Enabled: true})
	for _, actual := range []error{
		updateErr,
		h.Replace(t.Context(), before.ID, changed, nil),
	} {
		testcheck.ErrorIs(t, actual, frame.ErrContractMismatch, "conflicting release")
	}
	if _, err := h.Install(t.Context(), framehost.InstallationConfig{ID: "second", Plugin: changed}); !errors.Is(err, frame.ErrContractMismatch) {
		t.Fatalf("same release declared by another installation: %v", err)
	}
	if err := h.Replace(t.Context(), before.ID, plugin, before.Configuration); err != nil {
		t.Fatalf("equivalent replacement was refused: %v", err)
	}
	if after, _ := h.Installation(before.ID); after.Release != before.Release {
		t.Fatalf("equivalent replacement advanced release: %s", after.Release)
	}
}

type pausedInstallationStore struct {
	entered, resume chan struct{}
	paused          bool
}

func (s *pausedInstallationStore) CommitInstallation(context.Context, framehost.InstallationChange) (framehost.CommitState, error) {
	if s.paused {
		close(s.entered)
		<-s.resume
	}
	return framehost.Committed, nil
}
func (*pausedInstallationStore) ConfirmRestoredInstallations(context.Context) error { return nil }

func (*pausedInstallationStore) ConfirmInstallation(context.Context, framehost.InstallationID) error {
	return nil
}
func (*pausedInstallationStore) Installations(context.Context) ([]framehost.InstallationRecord, error) {
	return nil, nil
}

func TestHostCloseJoinsAdmittedInstallationChanges(t *testing.T) {
	for _, action := range []string{"install", "update", "uninstall"} {
		t.Run(action, func(t *testing.T) {
			ctx := testContext(t)
			store := &pausedInstallationStore{entered: make(chan struct{}), resume: make(chan struct{})}
			h := testHost(t, framehost.Config{Authority: installationAuthority(store)})
			plugin, err := framehost.Define(framehost.Definition{Revision: framevalue.Hash([]byte("original"))})
			testcheck.NoError(t, err)
			config := framehost.InstallationConfig{ID: "change", Plugin: plugin, Enabled: true}
			var before framehost.InstallationRecord
			if action != "install" {
				before, err = h.Install(ctx, config)
				testcheck.NoError(t, err)
			}
			store.paused = true
			finished := make(chan error, 1)
			go func() {
				var err error
				switch action {
				case "install":
					_, err = h.Install(ctx, config)
				case "update":
					config.Enabled = false
					_, err = h.Update(ctx, before, config)
				case "uninstall":
					err = h.Uninstall(ctx, config.ID)
				}
				finished <- err
			}()
			select {
			case <-store.entered:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			canceled, cancel := context.WithCancel(ctx)
			cancel()
			outcome, waitErr := h.Close(canceled)
			close(store.resume)
			if err = <-finished; err != nil {
				t.Fatal(err)
			}
			if outcome.Released || !errors.Is(waitErr, context.Canceled) {
				t.Fatalf("in-flight commit was reported released: %+v %v", outcome, waitErr)
			}
			if outcome, err = h.Close(ctx); !outcome.Released || err != nil {
				t.Fatalf("settled close: %+v %v", outcome, err)
			}
		})
	}
}

type waitingMetadata struct{ entered, resume chan struct{} }

func (m waitingMetadata) MarshalJSON() ([]byte, error) {
	close(m.entered)
	<-m.resume
	return []byte(`"metadata"`), nil
}

func TestActivationRegistrationEndsWhenPreparationReturns(t *testing.T) {
	ctx := testContext(t)
	h := testHost(t, framehost.Config{})
	descriptor := []byte(`{"protocol":"example"}`)
	value, err := framehost.NewDescriptorContract[string]("stage.value", "1", descriptor)
	testcheck.NoError(t, err)
	point, err := framehost.NewPortablePoint[string]("stage.point", "1", []byte(`{"type":"string"}`), value)
	testcheck.NoError(t, err)
	testcheck.NoError(t, h.Register(point, value))
	metadata := waitingMetadata{make(chan struct{}), make(chan struct{})}
	prepared := make(chan framehost.Setup, 1)
	plugin := installNative(t, h, "p", framehost.Unit{Declaration: framehost.UnitDeclaration{ID: "u", Profile: framehost.NativeGo, Exports: []framehost.ExportDeclaration{{Name: "e", Contract: point.Ref()}}}, Setup: func(_ context.Context, s framehost.Setup) ([]framehost.ExportValue, error) {
		prepared <- s
		return []framehost.ExportValue{{Name: "e", Contract: point.Ref(), Metadata: metadata, Value: "v"}}, nil
	}})
	finished := make(chan error, 1)
	go func() { _, err := h.Activate(ctx, source("p", plugin, "u", "e", point.Ref())); finished <- err }()
	select {
	case <-metadata.entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	setup := <-prepared
	err = setup.OnActivate(func(context.Context) error { t.Error("late activation ran"); return nil })
	close(metadata.resume)
	if !errors.Is(err, frame.ErrClosed) {
		t.Errorf("late activation registration: %v", err)
	}
	testcheck.NoError(t, <-finished)
}
