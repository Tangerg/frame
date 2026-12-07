package host_test

import (
	"context"
	"errors"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"weak"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	"github.com/Tangerg/frame/sdk/go/sqlite"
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
	_, err = host.Install(testContext(t), framehost.InstallationConfig{ID: framehost.InstallationID(id), Plugin: plugin, Enabled: true})
	testcheck.NoError(t, err)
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
		testcheck.Check(t, err)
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
	makeProvider := func(id, text string) framehost.ExportRef {
		plugin := installNative(t, host, id, framehost.Unit{Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo, Exports: []framehost.ExportDeclaration{{Name: "text", Contract: service.Ref()}}}, Setup: func(context.Context, framehost.Setup) ([]framehost.ExportValue, error) {
			return []framehost.ExportValue{framehost.Export("text", service).Value(text)}, nil
		}})
		return source(id, plugin, "main", "text", service.Ref())
	}
	left := makeProvider("left", "L")
	right := makeProvider("right", "R")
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
	_, err = host.Acquire(ctx, binding, config)
	testcheck.ErrorIs(t, err, framehost.ErrStaleBinding, "the original absence admitted a newly eligible provider")
	use, err := host.Acquire(ctx, again, config)
	testcheck.NoError(t, err)
	testcheck.NoError(t, framehost.BorrowExport(ctx, use, root, func(_ context.Context, value string) error {
		testcheck.Equal(t, value, "LR", "slots mixed")
		return nil
	}))
	_, err = use.Close(ctx)
	testcheck.NoError(t, err)
	testcheck.ErrorIs(t, host.Replace(ctx, "consumer", consumer, nil), nil, "returned Use.Close still retained installation")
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
	host := testHost(t, framehost.Config{Limits: framehost.Limits{MaxPublications: 1}})
	point, _ := framehost.NewPoint[map[string]string, func() string]("example.formatters", "1")
	testcheck.NoError(t, host.Register(point))
	metadata := map[string]string{"label": "first"}
	var setup framehost.Setup
	plugin := installNative(t, host, "format", framehost.Unit{Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo, Exports: []framehost.ExportDeclaration{{Name: "one", Contract: point.Ref()}}}, Setup: func(_ context.Context, s framehost.Setup) ([]framehost.ExportValue, error) {
		setup = s
		return []framehost.ExportValue{framehost.Offer("one", point).Value(metadata, func() string { return "one" })}, nil
	}})
	_, err := host.Activate(ctx, source("format", plugin, "main", "one", point.Ref()))
	testcheck.NoError(t, err)
	metadata["label"] = "mutated"
	snapshot, err := host.Snapshot(ctx, point.Ref())
	testcheck.NoError(t, err)
	candidates, err := framehost.Candidates(snapshot, point)
	testcheck.NoError(t, err)
	testcheck.Equal(t, candidates[0].Metadata["label"], "first", "metadata aliased setup")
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
	request := preparePublication(t, host, setup.InstanceID(), framehost.Offer("dynamic", point).Value(map[string]string{"label": "two"}, func() string { return "two" }))
	_, err = host.Publish(ctx, "publish-2", request)
	testcheck.ErrorIs(t, err, frame.ErrCapacity, "the live setup export occupies the only catalog slot")
	testcheck.NoError(t, host.Withdraw(ctx, candidates[0].ID()))
	_, err = host.Acquire(ctx, plan, framehost.UseConfig{Owner: owner, Scope: scope})
	testcheck.ErrorIs(t, err, framehost.ErrStaleBinding, "old read set accepted")
	testcheck.NoError(t, framehost.Borrow(ctx, use, selection, func(_ context.Context, values []func() string) error {
		testcheck.Equal(t, values[0](), "one", "old use value changed")
		return nil
	}))
	dynamic, err := host.Publish(ctx, "publish-2", request)
	testcheck.NoError(t, err)
	testcheck.Equal(t, dynamic.Source.Export, "dynamic", "wrong dynamic identity")
	next, _ := host.Snapshot(ctx, point.Ref())
	dynamicCandidates, _ := framehost.Candidates(next, point)
	nextSelection, _ := framehost.Select(next, point, "all@1", dynamicCandidates...)
	nextPlan, err := framehost.Capture(next, nextSelection.Ref())
	testcheck.NoError(t, err)
	_, err = nextPlan.Snapshot()
	testcheck.Error(t, err, "dynamic contribution gained durable reconstruction")
	_, err = use.Close(ctx)
	testcheck.NoError(t, err)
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
	testcheck.Error(t, <-activated, "late ready published after disable")
	testcheck.Await(t, ctx, released, "late actual resource leaked")
	snapshot, _ := host.Snapshot(ctx, contract.Ref())
	values, _ := snapshot.Candidates(contract.Ref())
	testcheck.Equal(t, len(values), 0, "fenced source remained public")
}

func TestParentCloseRacingChildAcquireLeavesNoReference(t *testing.T) {
	ctx := testContext(t)
	host := testHost(t, framehost.Config{})
	point, _ := framehost.NewPoint[string, string]("example.children", "1")
	testcheck.NoError(t, host.Register(point))
	plugin := installNative(t, host, "child", framehost.Unit{Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo, Exports: []framehost.ExportDeclaration{{Name: "value", Contract: point.Ref()}}}, Setup: func(context.Context, framehost.Setup) ([]framehost.ExportValue, error) {
		return []framehost.ExportValue{framehost.Offer("value", point).Value("metadata", "value")}, nil
	}})
	_, err := host.Activate(ctx, source("child", plugin, "main", "value", point.Ref()))
	testcheck.NoError(t, err)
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
		_, err = parent.Close(ctx)
		testcheck.NoError(t, err)
	}
	testcheck.ErrorIs(t, host.Replace(ctx, "child", plugin, nil), nil, "closed child leaked binding")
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
	_, err = host.Activate(ctx, source("portable", plugin, "main", "format", point.Ref()))
	testcheck.NoError(t, err)
	snapshot, _ := host.Snapshot(ctx, point.Ref())
	candidates, err := framehost.Candidates(snapshot, point)
	testcheck.NoError(t, err)
	testcheck.Equal(t, candidates[0].Metadata.Priority, 2, "portable metadata not decoded through original schema")
	_, err = host.PrepareMetadata(point.Ref(), []byte(`{"priority":"2"}`))
	testcheck.Error(t, err, "metadata schema ignored")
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
	_, err = h.Install(t.Context(), framehost.InstallationConfig{ID: "second", Plugin: changed})
	testcheck.ErrorIs(t, err, frame.ErrContractMismatch, "same release declared by another installation")
	testcheck.ErrorIs(t, h.Replace(t.Context(), before.ID, plugin, before.Configuration), nil, "equivalent replacement was refused")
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
			testcheck.Await(t, ctx, store.entered, "store.entered")
			canceled, cancel := context.WithCancel(ctx)
			cancel()
			outcome, waitErr := h.Close(canceled)
			close(store.resume)
			testcheck.NoError(t, <-finished)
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
	testcheck.Await(t, ctx, metadata.entered, "metadata.entered")
	setup := <-prepared
	err = setup.OnActivate(func(context.Context) error { t.Error("late activation ran"); return nil })
	close(metadata.resume)
	testcheck.ErrorIs(t, err, frame.ErrClosed, "late activation registration")
	testcheck.NoError(t, <-finished)
}

type retainedPayload [1 << 20]byte

func awaitCollected[T any](t *testing.T, value weak.Pointer[T]) {
	t.Helper()
	for range 100 {
		runtime.GC()
		if value.Value() == nil {
			return
		}
		runtime.Gosched()
	}
	t.Fatal("terminal handle retained its former resource owner")
}

func TestUnissuedHostRefusesClose(t *testing.T) {
	_, err := (framehost.Host{}).Close(t.Context())
	testcheck.ErrorIs(t, err, frame.ErrInvalid, "unissued Host admitted close")
}

func TestAdmissionCopiesFenceTheOriginalScopeAuthority(t *testing.T) {
	original := framehost.NewAdmission()
	copied := original
	grant, err := copied.OpenScope(t.Context(), "original")
	testcheck.NoError(t, err)
	testcheck.ErrorIs(t, original.ValidateScope(grant), nil, "copy issued another authority")
	original.FenceScope("original")
	testcheck.ErrorIs(t, copied.ValidateScope(grant), framehost.ErrFenced, "copy bypassed original fence")
	copied = framehost.Admission{}
	if copied.Valid() || !original.Valid() {
		t.Fatal("handle replacement changed the original authority")
	}
}

func TestHostCopiesAdvanceOneInstanceGenerationOwner(t *testing.T) {
	original, err := framehost.New(context.Background(), framehost.Config{})
	testcheck.NoError(t, err)
	defer original.Close(context.Background())
	copied := original
	units := make([]framehost.Unit, 0, 2)
	for _, id := range []framehost.UnitID{"first", "second"} {
		units = append(units, framehost.Unit{
			Declaration: framehost.UnitDeclaration{ID: id, Profile: framehost.NativeGo},
			Setup:       func(context.Context, framehost.Setup) ([]framehost.ExportValue, error) { return nil, nil },
		})
	}
	plugin, err := framehost.Define(framehost.Definition{Revision: framevalue.Hash([]byte("owner handles")), Units: units})
	testcheck.NoError(t, err)
	installed, err := original.Install(t.Context(), framehost.InstallationConfig{ID: "owner", Plugin: plugin, Enabled: true})
	testcheck.NoError(t, err)
	_, err = original.ActivateUnit(t.Context(), "", installed.Unit("first"))
	testcheck.NoError(t, err)
	_, err = copied.ActivateUnit(t.Context(), "", installed.Unit("second"))
	testcheck.NoError(t, err)
	observations := original.Observations()
	if len(observations) != 2 || observations[0].Generation == observations[1].Generation {
		t.Fatalf("copy originated another generation owner: %#v", observations)
	}
	copied = framehost.Host{}
	if copied.Valid() || len(original.Observations()) != 2 {
		t.Fatal("handle replacement changed the original Host")
	}
}

func TestHostCapturesTheIssuedApplicationLifetime(t *testing.T) {
	owner := frame.NewLifetime(context.Background())
	original := owner
	host, err := framehost.New(t.Context(), framehost.Config{Lifetime: owner})
	testcheck.NoError(t, err)
	owner = frame.Lifetime{}
	if owner.Valid() {
		t.Fatal("replacement handle stayed issued")
	}
	if outcome, err := host.Close(t.Context()); err != nil || !outcome.Released {
		t.Fatal(outcome, err)
	}
	if !original.IsClosing() {
		t.Fatal("Host lost its original lifetime after caller replacement")
	}
}

func TestCopiedWatchReleasesItsOriginalSubscription(t *testing.T) {
	host, err := framehost.New(context.Background(), framehost.Config{Limits: framehost.Limits{MaxWatches: 1}})
	testcheck.NoError(t, err)
	_, original, err := host.Watch(context.Background())
	testcheck.NoError(t, err)
	copied := original
	copied.Close()
	_, replacement, err := host.Watch(context.Background())
	testcheck.ErrorIs(t, err, nil, "copied handle closed the stream but retained its original subscription")
	original.Close()
	copied.Close()
	if _, extra, err := host.Watch(context.Background()); !errors.Is(err, frame.ErrCapacity) || extra.Valid() {
		t.Fatalf("original handle released another subscription: %v", err)
	}
	select {
	case _, open := <-original.Changes():
		if open {
			t.Fatal("copied handle did not close its original stream")
		}
	default:
		t.Fatal("original stream remains open")
	}
	replacement.Close()
	if outcome, err := host.Close(testContext(t)); err != nil || !outcome.Released {
		t.Fatalf("closed watch handles retained the host: %+v, %v", outcome, err)
	}
}

// durableDouble completes a test's persistence double into a Durable. The
// half a test does not exercise accepts every request.
type durableDouble struct {
	framehost.InstallationStore
	framehost.ExecutionProtection
	admission framehost.Admission
}

func (d durableDouble) BindHost() (framehost.Admission, framehost.Durable) { return d.admission, d }
func (durableDouble) Epoch() uint64                                        { return 1 }

func installationAuthority(store framehost.InstallationStore) durableDouble {
	return durableDouble{InstallationStore: store, ExecutionProtection: acceptedProtection{}, admission: framehost.NewAdmission()}
}

func protectionAuthority(protection framehost.ExecutionProtection) durableDouble {
	return durableDouble{InstallationStore: acceptedInstallations{}, ExecutionProtection: protection, admission: framehost.NewAdmission()}
}

type acceptedProtection struct{}

func (acceptedProtection) ApproveUse(context.Context, framehost.UseApproval) (framehost.CommitState, error) {
	return framehost.Committed, nil
}
func (acceptedProtection) SettleUse(context.Context, framehost.UseApproval, frame.ReleaseProof) error {
	return nil
}

type acceptedInstallations struct{}

func (acceptedInstallations) CommitInstallation(context.Context, framehost.InstallationChange) (framehost.CommitState, error) {
	return framehost.Committed, nil
}
func (acceptedInstallations) ConfirmRestoredInstallations(context.Context) error { return nil }

func (acceptedInstallations) ConfirmInstallation(context.Context, framehost.InstallationID) error {
	return nil
}
func (acceptedInstallations) Installations(context.Context) ([]framehost.InstallationRecord, error) {
	return nil, nil
}

type authorityProbeDriver struct {
	framehost.Driver
	called *bool
}

func (d authorityProbeDriver) Profile() framehost.Profile {
	*d.called = true
	return "test.authority-admission"
}

func TestHostRejectsUnissuedAuthorityBeforeDriverCallbacks(t *testing.T) {
	for _, test := range []struct {
		name      string
		authority framehost.Authority
	}{
		{"unissued admission", framehost.Admission{}},
		{"unissued store", sqlite.Store{}},
		{"durable without epoch", zeroEpochDurable{protectionAuthority(acceptedProtection{})}},
	} {
		t.Run(test.name, func(t *testing.T) {
			called := false
			host, err := framehost.New(t.Context(), framehost.Config{Authority: test.authority, Drivers: []framehost.Driver{authorityProbeDriver{called: &called}}})
			if host.Valid() {
				_, _ = host.Close(t.Context())
			}
			if host.Valid() || !errors.Is(err, frame.ErrInvalid) {
				t.Errorf("unissued authority admitted: host=%t, error=%v", host.Valid(), err)
			}
			if called {
				t.Error("driver callback ran before authority validation")
			}
		})
	}
}

type zeroEpochDurable struct{ durableDouble }

func (d zeroEpochDurable) BindHost() (framehost.Admission, framehost.Durable) { return d.admission, d }
func (zeroEpochDurable) Epoch() uint64                                        { return 0 }

func TestHostDerivesAdmissionAndEpochFromItsDurableAuthority(t *testing.T) {
	admission := framehost.NewAdmission()
	store, err := sqlite.Open(t.Context(), sqlite.Config{Path: filepath.Join(t.TempDir(), "host.db"), Admission: admission})
	testcheck.NoError(t, err)
	t.Cleanup(func() { testcheck.Check(t, store.Close()) })
	host := testHost(t, framehost.Config{Authority: store})
	if host.Admission() != admission || host.Epoch() != store.Epoch() || host.Durable() != framehost.Durable(store) {
		t.Fatalf("host kept another authority: epoch=%d, store epoch=%d", host.Epoch(), store.Epoch())
	}
	volatile := testHost(t, framehost.Config{Authority: admission})
	if volatile.Admission() != admission || volatile.Durable() != nil || volatile.Epoch() != 1 {
		t.Fatalf("volatile host gained durable authority: epoch=%d", volatile.Epoch())
	}
}

type resultStore struct {
	state   framehost.CommitState
	confirm error
}

func (s resultStore) CommitInstallation(context.Context, framehost.InstallationChange) (framehost.CommitState, error) {
	return s.state, nil
}
func (resultStore) ConfirmRestoredInstallations(context.Context) error { return nil }

func (s resultStore) ConfirmInstallation(context.Context, framehost.InstallationID) error {
	return s.confirm
}
func (s resultStore) Installations(context.Context) ([]framehost.InstallationRecord, error) {
	return nil, nil
}

func TestInstallationReportsTheOriginalCommit(t *testing.T) {
	plugin, err := framehost.Define(framehost.Definition{Revision: framevalue.Hash([]byte("test")), Units: []framehost.Unit{{Declaration: framehost.UnitDeclaration{ID: "sample", Profile: framehost.NativeGo}, Setup: func(context.Context, framehost.Setup) ([]framehost.ExportValue, error) { return nil, nil }}}})
	testcheck.NoError(t, err)
	for _, state := range []framehost.CommitState{framehost.NotCommitted, framehost.CommitIndeterminate, framehost.Committed} {
		t.Run(string(state), func(t *testing.T) {
			host, err := framehost.New(t.Context(), framehost.Config{Authority: installationAuthority(resultStore{state, errors.New("confirmation unavailable")})})
			testcheck.NoError(t, err)
			record, err := host.Install(t.Context(), framehost.InstallationConfig{ID: "sample", Plugin: plugin})
			if err == nil || framehost.InstallationConclusion(err) != state {
				t.Fatalf("state %s: %v", state, err)
			}
			testcheck.Equal(t, (record.ID != ""), (state == framehost.Committed), "only committed records may be returned")
		})
	}
}

type instanceExitDiagnostic struct {
	lifetime frame.Lifetime
	once     sync.Once
	forward  func()
}

func (e *instanceExitDiagnostic) Error() string {
	if outcome, closing := e.lifetime.CloseOutcome(); closing && outcome.Released {
		e.once.Do(e.forward)
	}
	return "original instance cleanup diagnostic"
}

func TestConfirmedInstanceExitAllowsSuccessorBeforeDiagnosticForwarding(t *testing.T) {
	for _, lateProof := range []bool{false, true} {
		name := "cleanup proves release"
		if lateProof {
			name = "late release proof"
		}
		t.Run(name, func(t *testing.T) {
			ctx := testContext(t)
			host, err := framehost.New(ctx, framehost.Config{})
			testcheck.NoError(t, err)
			var resource frame.ResourceHandle
			t.Cleanup(func() {
				if resource.Valid() {
					testcheck.Check(t, resource.ConfirmReleased(nil))
				}
				if outcome, err := host.Close(ctx); !outcome.Released || err != nil && !errors.Is(err, frame.ErrCloseFailed) {
					t.Errorf("host close: %+v, %v", outcome, err)
				}
			})
			var prepares atomic.Int32
			var originalID, successorID string
			diagnostic := &instanceExitDiagnostic{}
			plugin := installNative(t, host, "successor", framehost.Unit{
				Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo},
				Setup: func(_ context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
					if prepares.Add(1) != 1 {
						successorID = setup.InstanceID()
						return nil, nil
					}
					originalID, diagnostic.lifetime = setup.InstanceID(), setup.Lifetime()
					var err error
					resource, err = setup.Own(frame.Resource{Name: "original execution", Close: func(context.Context) (frame.ReleaseState, error) {
						if lateProof {
							return frame.ResourceUnconfirmed, diagnostic
						}
						return frame.ResourceReleased, diagnostic
					}})
					return nil, err
				},
			})
			root := framehost.UnitRef{InstallationID: "successor", Release: plugin.Revision(), UnitID: "main"}
			var successorErr error
			diagnostic.forward = func() { _, successorErr = host.ActivateUnit(ctx, "", root) }
			_, err = host.ActivateUnit(ctx, "", root)
			testcheck.NoError(t, err)
			testcheck.NoError(t, host.RetireInstance(ctx, originalID))
			exit := diagnostic.lifetime.BeginClose(frame.ErrClosed)
			outcome, err := exit.Wait(ctx)
			if lateProof {
				if outcome.Released || !errors.Is(err, frame.ErrUnconfirmedRelease) {
					t.Fatalf("unconfirmed cleanup became exit proof: %+v, %v", outcome, err)
				}
				if _, err := host.ActivateUnit(ctx, "", root); !errors.Is(err, framehost.ErrInUse) || prepares.Load() != 1 {
					t.Fatalf("successor overlapped unconfirmed resources: prepares=%d error=%v", prepares.Load(), err)
				}
				testcheck.NoError(t, resource.ConfirmReleased(nil))
			} else if !outcome.Released || !errors.Is(err, frame.ErrCloseFailed) {
				t.Fatalf("original exit lost its conclusion: %+v, %v", outcome, err)
			}
			testcheck.NoError(t, host.WaitInstanceRetired(ctx, originalID))
			if successorErr != nil || prepares.Load() != 2 || successorID == "" || successorID == originalID {
				t.Fatalf("confirmed exit still blocked its successor: prepares=%d successor=%q error=%v", prepares.Load(), successorID, successorErr)
			}
			plan, err := host.ActivateUnit(ctx, "", root)
			testcheck.NoError(t, err)
			current, err := plan.RootInstance()
			testcheck.NoError(t, err)
			if current != successorID || prepares.Load() != 2 {
				t.Fatalf("original diagnostic completion withdrew its successor: current=%q prepares=%d", current, prepares.Load())
			}
		})
	}
}

func TestInstanceObservationProjectsOriginalCloseEvidence(t *testing.T) {
	ctx := testContext(t)
	host, err := framehost.New(context.Background(), framehost.Config{})
	testcheck.NoError(t, err)
	var handle frame.ResourceHandle
	t.Cleanup(func() {
		if handle.Valid() {
			testcheck.Check(t, handle.ConfirmReleased(nil))
		}
		outcome, err := host.Close(testContext(t))
		if !outcome.Released {
			t.Errorf("host did not release after original proof: %+v, %v", outcome, err)
		}
	})
	service, err := framehost.NewContract[string]("diagnostics.output", "1")
	testcheck.NoError(t, err)
	testcheck.NoError(t, host.Register(service))
	cleanupFailure := errors.New("original connection still lacks termination evidence")
	var setup framehost.Setup
	var cleanupCalls atomic.Int64
	plugin := installNative(t, host, "diagnostics", framehost.Unit{
		Declaration: framehost.UnitDeclaration{
			ID:      "main",
			Profile: framehost.NativeGo,
			Exports: []framehost.ExportDeclaration{{Name: "output", Contract: service.Ref()}},
		},
		Setup: func(_ context.Context, current framehost.Setup) ([]framehost.ExportValue, error) {
			setup = current
			var err error
			handle, err = current.Own(frame.Resource{
				Name: "original connection",
				Close: func(context.Context) (frame.ReleaseState, error) {
					cleanupCalls.Add(1)
					return frame.ResourceUnconfirmed, cleanupFailure
				},
			})
			if err != nil {
				return nil, err
			}
			return []framehost.ExportValue{framehost.Export("output", service).Value("value")}, nil
		},
	})
	_, err = host.Activate(ctx, source("diagnostics", plugin, "main", "output", service.Ref()))
	testcheck.NoError(t, err)
	ready := host.Observations()
	if len(ready) != 1 || ready[0].State != framehost.Ready || ready[0].Close != nil {
		t.Fatalf("ready observation invented an exit: %+v", ready)
	}
	testcheck.NoError(t, host.RetireInstance(ctx, setup.InstanceID()))
	exit := setup.Lifetime().BeginClose(frame.ErrClosed)
	original, err := exit.Wait(ctx)
	if !errors.Is(err, frame.ErrUnconfirmedRelease) || original.Released {
		t.Fatalf("cleanup failure became release proof: %+v, %v", original, err)
	}
	observations := host.Observations()
	if len(observations) != 1 || observations[0].State != framehost.CloseFailed {
		t.Fatalf("unconfirmed instance was hidden: %+v", observations)
	}
	observed := observations[0].Close
	if observed == nil || observed.ID != original.ID || observed.Released ||
		!slices.Equal(observed.Pending, []string{"original connection"}) ||
		!slices.Equal(observed.Failures, []frame.CloseFailure{{Resource: "original connection", Detail: cleanupFailure.Error()}}) {
		t.Fatalf("observation lost original exit evidence: %+v", observed)
	}
	observed.ID = 0
	observed.Pending[0] = "changed projection"
	observed.Failures[0].Detail = "changed projection"
	fresh := host.Observations()[0].Close
	if fresh.ID != original.ID || !slices.Equal(fresh.Pending, original.Pending) || !slices.Equal(fresh.Failures, original.Failures) {
		t.Fatalf("mutable observation changed the original exit: %+v", fresh)
	}
	testcheck.NoError(t, handle.ConfirmReleased(nil))
	testcheck.NoError(t, host.WaitInstanceRetired(ctx, setup.InstanceID()))
	final, err := exit.WaitReleased(ctx)
	if !final.Released || final.ID != original.ID || err == nil || !slices.Equal(final.Failures, original.Failures) {
		t.Fatalf("late proof replaced original diagnostics: %+v, %v", final, err)
	}
	if cleanupCalls.Load() != 1 || len(host.Observations()) != 0 {
		t.Fatalf("late proof replayed cleanup or retained a terminal instance: calls=%d observations=%+v", cleanupCalls.Load(), host.Observations())
	}
}

type diagnosticUseOwner struct {
	id     string
	values []framevalue.Digest
	reads  int
}

func (o *diagnosticUseOwner) registration() framehost.UseOwner {
	return framehost.UseOwner{ID: o.id, Held: func(context.Context, framehost.InstallationID) ([]framevalue.Digest, error) {
		o.reads++
		return o.values, nil
	}}
}

func TestRetainedDependenciesIdentifyTheirOriginalOwners(t *testing.T) {
	admission := framehost.NewAdmission()
	dependency := framehost.ReleaseRef{InstallationID: "original", Release: framevalue.Hash([]byte("release"))}
	documents := &diagnosticUseOwner{id: "consumer.documents", values: []framevalue.Digest{dependency.Release}}
	tasks := &diagnosticUseOwner{id: "consumer.tasks", values: []framevalue.Digest{dependency.Release, dependency.Release}}
	for _, owner := range []*diagnosticUseOwner{tasks, documents} {
		testcheck.NoError(t, admission.RegisterUseOwner(owner.registration()))
	}
	retained, err := admission.Retained(t.Context(), "original")
	testcheck.NoError(t, err)
	expected := []framehost.RetainedDependency{
		{OwnerID: documents.id, Dependency: dependency},
		{OwnerID: tasks.id, Dependency: dependency},
	}
	if !slices.Equal(retained, expected) {
		t.Fatalf("retention lost original owner identity: %+v", retained)
	}
	retained[0].Dependency.Release = framevalue.Hash([]byte("changed projection"))
	retained[0].OwnerID = "changed projection"
	testcheck.Equal(t, documents.values[0], dependency.Release, "diagnostic projection mutated its business owner")
	admission.RequireRecovery(errors.New("another owner needs recovery"))
	documents.values = nil
	fresh, err := admission.Retained(t.Context(), "original")
	if err != nil || !slices.Equal(fresh, expected[1:]) {
		t.Fatalf("diagnostics did not read current original records behind recovery: %+v, %v", fresh, err)
	}
	testcheck.ErrorIs(t, admission.CheckUnused(t.Context(), "original"), framehost.ErrInUse, "destructive commands observed a different retention source")
	if documents.reads != 3 || tasks.reads != 3 {
		t.Fatalf("retention reads were cached or duplicated: documents=%d tasks=%d", documents.reads, tasks.reads)
	}
}

func TestScopeObservationDoesNotReopenAFencedGenerationDuringRecovery(t *testing.T) {
	ctx := testContext(t)
	admission := framehost.NewAdmission()
	const id framehost.ScopeID = "original-scope"
	if observed, exists := admission.Scope(id); exists {
		t.Fatalf("unknown scope was invented: %+v", observed)
	}
	grant, err := admission.OpenScope(ctx, id)
	testcheck.NoError(t, err)
	original, exists := admission.Scope(id)
	if !exists || original.ID != id || original.Generation != grant.Generation() || original.Fenced {
		t.Fatalf("scope observation does not identify original grant: %+v", original)
	}
	admission.RequireRecovery(errors.New("restore original resource evidence"))
	entered := make(chan struct{})
	release := make(chan struct{})
	released := false
	t.Cleanup(func() {
		if !released {
			close(release)
		}
	})
	maintenance := make(chan error, 1)
	go func() {
		maintenance <- admission.Maintenance(ctx, func(context.Context) error {
			close(entered)
			<-release
			return nil
		})
	}()
	testcheck.Await(t, ctx, entered, "entered")
	fenced := make(chan struct{})
	go func() {
		admission.FenceScope(id)
		close(fenced)
	}()
	testcheck.Await(t, ctx, fenced, "scope fence waited for the occupied admission gate")
	observed, exists := admission.Scope(id)
	if !exists || observed.Generation != original.Generation || !observed.Fenced {
		t.Fatalf("recovery hid the original local fence: %+v", observed)
	}
	testcheck.ErrorIs(t, admission.ValidateScope(grant), framehost.ErrFenced, "fenced grant remained usable")
	close(release)
	released = true
	testcheck.NoError(t, <-maintenance)
	_, err = admission.OpenScope(ctx, id)
	testcheck.ErrorIs(t, err, framehost.ErrRecoveryRequired, "scope reopened before recovery completed")
	testcheck.NoError(t, admission.Recover(ctx, func(context.Context) error { return nil }))
	recovered, _ := admission.Scope(id)
	if recovered != observed || !errors.Is(admission.ValidateScope(grant), framehost.ErrFenced) {
		t.Fatalf("recovery reopened the original scope: %+v", recovered)
	}
	renewed, err := admission.OpenScope(ctx, id)
	testcheck.NoError(t, err)
	current, _ := admission.Scope(id)
	if current.Fenced || current.Generation != original.Generation+1 || renewed.Generation() != current.Generation {
		t.Fatalf("explicit reopening did not create a new generation: %+v", current)
	}
	testcheck.NoError(t, admission.ValidateScope(renewed))
	testcheck.ErrorIs(t, admission.ValidateScope(grant), framehost.ErrFenced, "new scope generation revived an old grant")
}

func TestInstallationRestorationPreservesScopeRevocation(t *testing.T) {
	for _, change := range []string{"fence", "disable", "remove"} {
		t.Run(change, func(t *testing.T) {
			ctx := testContext(t)
			store := newRestorationStore()
			host := testHost(t, framehost.Config{Authority: installationAuthority(store)})
			var grant framehost.ScopeGrant
			plugin := installNative(t, host, "original", framehost.Unit{
				Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo},
				Setup: func(_ context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
					grant = setup.ScopeGrant()
					return nil, nil
				},
			})
			plan, err := host.PlanUnit(ctx, "", framehost.UnitRef{InstallationID: "original", Release: plugin.Revision(), UnitID: "main"}, nil)
			testcheck.NoError(t, err)
			_, err = host.ActivatePlan(ctx, "", plan)
			testcheck.NoError(t, err)
			testcheck.NoError(t, host.Retire(ctx, "original"))
			testcheck.NoError(t, host.WaitRetired(ctx, "original"))
			record, found := host.Installation("original")
			if !found {
				t.Fatal("retirement erased the installation")
			}
			records := []framehost.InstallationRecord{record}
			switch change {
			case "fence":
				testcheck.NoError(t, host.Disable(ctx, "original"))
			case "disable":
				records[0].Enabled = false
			case "remove":
				records = nil
			}
			store.setRecords(records...)
			testcheck.NoError(t, host.Restore(ctx, []*framehost.Plugin{plugin}))
			testcheck.ErrorIs(t, host.Admission().ValidateScope(grant), framehost.ErrFenced, "restoration changed original revocation")
			_, err = host.Close(ctx)
			testcheck.NoError(t, err)
			testcheck.ErrorIs(t, host.Restore(ctx, []*framehost.Plugin{plugin}), frame.ErrClosed, "closed host accepted restoration")
		})
	}
}
