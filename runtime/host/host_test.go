package host_test

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Tangerg/frame/internal/testcheck"
	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/runtime/sqlite"
	"github.com/Tangerg/frame/sdk/go"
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

func installNative(t *testing.T, host framehost.Host, id string, units ...frame.Unit) *frame.Plugin {
	t.Helper()
	plugin, err := frame.Define(frame.Definition{Revision: framevalue.Hash([]byte(id)), Units: units})
	testcheck.NoError(t, err)
	_, err = host.Install(testContext(t), framehost.InstallationConfig{ID: frame.InstallationID(id), Plugin: plugin, Enabled: true})
	testcheck.NoError(t, err)
	return plugin
}

func source(id string, plugin *frame.Plugin, unit, name string, contract frame.ContractRef) frame.ExportRef {
	return frame.ExportRef{InstallationID: frame.InstallationID(id), Release: plugin.Revision(), UnitID: frame.UnitID(unit), Export: name, Contract: contract}
}

func exportRoots(roots ...frame.ExportRef) framehost.PlanRequest {
	return framehost.PlanRequest{Roots: roots}
}

func unitRoot(root frame.UnitRef) framehost.PlanRequest {
	return framehost.PlanRequest{UnitRoots: []frame.UnitRef{root}}
}

func activate(ctx context.Context, host framehost.Host, request framehost.PlanRequest) (framehost.BindingPlan, error) {
	plan, err := host.Plan(ctx, request)
	if err != nil {
		return framehost.BindingPlan{}, err
	}
	return host.Activate(ctx, plan)
}

func acquire(ctx context.Context, host framehost.Host, request framehost.PlanRequest, config framehost.UseConfig) (framehost.Use, error) {
	plan, err := host.Plan(ctx, request)
	if err != nil {
		return framehost.Use{}, err
	}
	return host.Acquire(ctx, plan, config)
}

func start(ctx context.Context, host framehost.Host, grant framehost.ScopeGrant, root frame.UnitRef) (framehost.RunningUnit, error) {
	plan, err := host.Plan(ctx, unitRoot(root))
	if err != nil {
		return framehost.RunningUnit{}, err
	}
	return host.Start(ctx, grant, plan)
}

func installCleanupProbe(t *testing.T, host framehost.Host, installation, resource string) (frame.UnitRef, *atomic.Int64) {
	t.Helper()
	count := new(atomic.Int64)
	unit := frame.Unit{
		Declaration: frame.UnitDeclaration{ID: "main", Profile: frame.NativeGo},
		Setup: func(_ context.Context, setup frame.Setup) ([]frame.ExportValue, error) {
			_, err := setup.Cleanup(resource, func() error { count.Add(1); return nil })
			return nil, err
		},
	}
	plugin := installNative(t, host, installation, unit)
	return frame.UnitRef{InstallationID: frame.InstallationID(installation), Release: plugin.Revision(), UnitID: unit.Declaration.ID}, count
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
	service, _ := frame.NewContract[string]("example.text", "1")
	testcheck.NoError(t, host.Register(service))
	makeProvider := func(id, text string) frame.ExportRef {
		plugin := installNative(t, host, id, frame.Unit{Declaration: frame.UnitDeclaration{ID: "main", Profile: frame.NativeGo, Exports: []frame.ExportDeclaration{{Name: "text", Contract: service.Ref()}}}, Setup: func(context.Context, frame.Setup) ([]frame.ExportValue, error) {
			return []frame.ExportValue{frame.Export("text", service).Value(text)}, nil
		}})
		return source(id, plugin, "main", "text", service.Ref())
	}
	left := makeProvider("left", "L")
	right := makeProvider("right", "R")
	optional, _ := frame.NewContract[string]("example.optional", "1")
	testcheck.NoError(t, host.Register(optional))
	var setups atomic.Int64
	consumer := installNative(t, host, "consumer", frame.Unit{Declaration: frame.UnitDeclaration{ID: "main", Profile: frame.NativeGo, Exports: []frame.ExportDeclaration{{Name: "text", Contract: service.Ref()}}, Imports: []frame.ImportDeclaration{{Slot: "left", Contract: service.Ref(), Fixed: []frame.ExportRef{left}}, {Slot: "right", Contract: service.Ref(), Fixed: []frame.ExportRef{right}}, {Slot: "optional", Contract: optional.Ref(), Optional: true}}}, Setup: func(_ context.Context, setup frame.Setup) ([]frame.ExportValue, error) {
		setups.Add(1)
		leftValue, err := frame.Required("left", service).Get(setup)
		if err != nil {
			return nil, err
		}
		rightValue, err := frame.Required("right", service).Get(setup)
		if err != nil {
			return nil, err
		}
		_, found, err := frame.Optional("optional", optional).Get(setup)
		if err != nil || found {
			return nil, errors.New("optional binding changed")
		}
		if _, found, err := frame.Optional("optional", frame.Contract[string]{}).Get(setup); !errors.Is(err, frame.ErrInvalid) || found {
			return nil, errors.New("optional absence admitted an undeclared contract")
		}
		return []frame.ExportValue{frame.Export("text", service).Value(leftValue + rightValue)}, nil
	}})
	root := source("consumer", consumer, "main", "text", service.Ref())
	binding, err := activate(ctx, host, exportRoots(root))
	testcheck.NoError(t, err)
	installNative(t, host, "late", frame.Unit{Declaration: frame.UnitDeclaration{ID: "main", Profile: frame.NativeGo, Exports: []frame.ExportDeclaration{{Name: "optional", Contract: optional.Ref()}}}, Setup: func(context.Context, frame.Setup) ([]frame.ExportValue, error) {
		return []frame.ExportValue{frame.Export("optional", optional).Value("late")}, nil
	}})
	again, err := host.Plan(ctx, exportRoots(root))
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
	testcheck.ErrorIs(t, host.Replace(ctx, "consumer", consumer, nil, nil), nil, "returned Use.Close still retained installation")
}

func TestOptionalImportRefusesMissingSetup(t *testing.T) {
	contract, err := frame.NewContract[string]("example.optional", "1")
	testcheck.NoError(t, err)
	if _, found, err := frame.Optional("optional", contract).Get(framehost.Setup{}); !errors.Is(err, frame.ErrInvalid) || found {
		t.Fatalf("missing setup was accepted: found=%v, %v", found, err)
	}
}

func TestPointReadSetMetadataAndWithdrawal(t *testing.T) {
	ctx := testContext(t)
	host := testHost(t, framehost.Config{Limits: framehost.Limits{MaxPublications: 1}})
	point, _ := frame.NewPoint[map[string]string, func() string]("example.formatters", "1")
	testcheck.NoError(t, host.Register(point))
	metadata := map[string]string{"label": "first"}
	var setup frame.Setup
	plugin := installNative(t, host, "format", frame.Unit{Declaration: frame.UnitDeclaration{ID: "main", Profile: frame.NativeGo, Exports: []frame.ExportDeclaration{{Name: "one", Contract: point.Ref()}}}, Setup: func(_ context.Context, s frame.Setup) ([]frame.ExportValue, error) {
		setup = s
		return []frame.ExportValue{frame.Offer("one", point).Value(metadata, func() string { return "one" })}, nil
	}})
	_, err := activate(ctx, host, exportRoots(source("format", plugin, "main", "one", point.Ref())))
	testcheck.NoError(t, err)
	metadata["label"] = "mutated"
	snapshot, err := host.Snapshot(ctx, "", point.Ref())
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
	request := preparePublication(t, host, setup.InstanceID(), frame.Offer("dynamic", point).Value(map[string]string{"label": "two"}, func() string { return "two" }))
	_, err = host.Publish(ctx, request)
	testcheck.ErrorIs(t, err, frame.ErrCapacity, "the live setup export occupies the only catalog slot")
	testcheck.NoError(t, host.Withdraw(ctx, candidates[0].ID()))
	_, err = host.Acquire(ctx, plan, framehost.UseConfig{Owner: owner, Scope: scope})
	testcheck.ErrorIs(t, err, framehost.ErrStaleBinding, "old read set accepted")
	testcheck.NoError(t, framehost.Borrow(ctx, use, selection, func(_ context.Context, values []func() string) error {
		testcheck.Equal(t, values[0](), "one", "old use value changed")
		return nil
	}))
	dynamic, err := host.Publish(ctx, request)
	testcheck.NoError(t, err)
	next, _ := host.Snapshot(ctx, "", point.Ref())
	dynamicCandidates, _ := framehost.Candidates(next, point)
	if len(dynamicCandidates) != 1 || dynamicCandidates[0].ID() != dynamic.ID || dynamicCandidates[0].Source().Export != "dynamic" {
		t.Fatalf("publication did not become the only member: %+v, %+v", dynamic, dynamicCandidates)
	}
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
	contract, _ := frame.NewContract[string]("example.late", "1")
	testcheck.NoError(t, host.Register(contract))
	started := make(chan struct{})
	resume := make(chan struct{})
	released := make(chan struct{})
	plugin := installNative(t, host, "late", frame.Unit{Declaration: frame.UnitDeclaration{ID: "main", Profile: frame.NativeGo, Exports: []frame.ExportDeclaration{{Name: "value", Contract: contract.Ref()}}}, Setup: func(_ context.Context, setup frame.Setup) ([]frame.ExportValue, error) {
		if _, err := setup.Cleanup("late resource", func() error { close(released); return nil }); err != nil {
			return nil, err
		}
		close(started)
		<-resume
		return []frame.ExportValue{frame.Export("value", contract).Value("too late")}, nil
	}})
	activated := make(chan error, 1)
	go func() {
		_, err := activate(ctx, host, exportRoots(source("late", plugin, "main", "value", contract.Ref())))
		activated <- err
	}()
	<-started
	testcheck.NoError(t, host.Disable(ctx, "late", nil))
	close(resume)
	testcheck.ErrorIs(t, <-activated, framehost.ErrStaleBinding, "late ready after disable")
	testcheck.Await(t, ctx, released, "late actual resource leaked")
	snapshot, _ := host.Snapshot(ctx, "", contract.Ref())
	values, _ := snapshot.Candidates(contract.Ref())
	testcheck.Equal(t, len(values), 0, "fenced source remained public")
}

func TestParentCloseRacingChildAcquireLeavesNoReference(t *testing.T) {
	ctx := testContext(t)
	host := testHost(t, framehost.Config{})
	point, _ := frame.NewPoint[string, string]("example.children", "1")
	testcheck.NoError(t, host.Register(point))
	plugin := installNative(t, host, "child", frame.Unit{Declaration: frame.UnitDeclaration{ID: "main", Profile: frame.NativeGo, Exports: []frame.ExportDeclaration{{Name: "value", Contract: point.Ref()}}}, Setup: func(context.Context, frame.Setup) ([]frame.ExportValue, error) {
		return []frame.ExportValue{frame.Offer("value", point).Value("metadata", "value")}, nil
	}})
	_, err := activate(ctx, host, exportRoots(source("child", plugin, "main", "value", point.Ref())))
	testcheck.NoError(t, err)
	snapshot, _ := host.Snapshot(ctx, "", point.Ref())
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
	testcheck.ErrorIs(t, host.Replace(ctx, "child", plugin, nil, nil), nil, "closed child leaked binding")
}

func TestPortablePointHasIndependentMetadataAndValueIdentity(t *testing.T) {
	ctx := testContext(t)
	host := testHost(t, framehost.Config{})
	descriptor := []byte(`{"protocol":"example","methods":["format"]}`)
	valueContract, err := frame.NewDescriptorContract[func() string]("example.portable.format", "1", descriptor)
	testcheck.NoError(t, err)
	type Metadata struct {
		Priority int `json:"priority"`
	}
	point, err := frame.NewPortablePoint[Metadata]("example.portable.formatters", "1", []byte(`{"type":"object","properties":{"priority":{"type":"integer"}},"required":["priority"],"additionalProperties":false}`), valueContract)
	testcheck.NoError(t, err)
	if point.Ref().Digest == valueContract.Ref().Digest || point.ValueContract() != valueContract.Ref() {
		t.Fatal("point relabelled callable contract")
	}
	testcheck.NoError(t, host.Register(valueContract, point))
	metadata, _ := framevalue.ParseJSON([]byte(`{"priority":2}`))
	plugin := installNative(t, host, "portable", frame.Unit{Declaration: frame.UnitDeclaration{ID: "main", Profile: frame.NativeGo, Exports: []frame.ExportDeclaration{{Name: "format", Contract: point.Ref()}}}, Setup: func(_ context.Context, setup frame.Setup) ([]frame.ExportValue, error) {
		actual, err := setup.(framehost.Setup).ValueContract(point.Ref())
		if err != nil || actual != valueContract.Ref() {
			return nil, errors.New("wrong value contract")
		}
		return []frame.ExportValue{{Name: "format", Contract: point.Ref(), Metadata: metadata, Value: func() string { return "ok" }}}, nil
	}})
	_, err = activate(ctx, host, exportRoots(source("portable", plugin, "main", "format", point.Ref())))
	testcheck.NoError(t, err)
	snapshot, _ := host.Snapshot(ctx, "", point.Ref())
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
	changed, err := frame.Define(frame.Definition{Revision: plugin.Revision(), Units: []frame.Unit{{Declaration: frame.UnitDeclaration{ID: "new", Profile: frame.NativeGo}, Setup: func(context.Context, frame.Setup) ([]frame.ExportValue, error) { return nil, nil }}}})
	testcheck.NoError(t, err)
	_, updateErr := h.Update(t.Context(), before, framehost.InstallationConfig{ID: before.ID, Plugin: changed, Enabled: true})
	for _, actual := range []error{
		updateErr,
		h.Replace(t.Context(), before.ID, changed, nil, nil),
	} {
		testcheck.ErrorIs(t, actual, frame.ErrContractMismatch, "conflicting release")
	}
	_, err = h.Install(t.Context(), framehost.InstallationConfig{ID: "second", Plugin: changed})
	testcheck.ErrorIs(t, err, frame.ErrContractMismatch, "same release declared by another installation")
	testcheck.ErrorIs(t, h.Replace(t.Context(), before.ID, plugin, before.Configuration, nil), nil, "equivalent replacement was refused")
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
func (*pausedInstallationStore) Installations(context.Context) ([]framehost.InstallationRecord, error) {
	return nil, nil
}

func TestHostCloseJoinsAdmittedInstallationChanges(t *testing.T) {
	for _, action := range []string{"install", "update", "uninstall"} {
		t.Run(action, func(t *testing.T) {
			ctx := testContext(t)
			store := &pausedInstallationStore{entered: make(chan struct{}), resume: make(chan struct{})}
			h := testHost(t, framehost.Config{Authority: installationAuthority(store)})
			plugin, err := frame.Define(frame.Definition{Revision: framevalue.Hash([]byte("original"))})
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
					err = h.Uninstall(ctx, config.ID, nil)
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
	value, err := frame.NewDescriptorContract[string]("stage.value", "1", descriptor)
	testcheck.NoError(t, err)
	point, err := frame.NewPortablePoint[string]("stage.point", "1", []byte(`{"type":"string"}`), value)
	testcheck.NoError(t, err)
	testcheck.NoError(t, h.Register(point, value))
	metadata := waitingMetadata{make(chan struct{}), make(chan struct{})}
	prepared := make(chan frame.Setup, 1)
	plugin := installNative(t, h, "p", frame.Unit{Declaration: frame.UnitDeclaration{ID: "u", Profile: frame.NativeGo, Exports: []frame.ExportDeclaration{{Name: "e", Contract: point.Ref()}}}, Setup: func(_ context.Context, s frame.Setup) ([]frame.ExportValue, error) {
		prepared <- s
		return []frame.ExportValue{{Name: "e", Contract: point.Ref(), Metadata: metadata, Value: "v"}}, nil
	}})
	finished := make(chan error, 1)
	go func() {
		_, err := activate(ctx, h, exportRoots(source("p", plugin, "u", "e", point.Ref())))
		finished <- err
	}()
	testcheck.Await(t, ctx, metadata.entered, "metadata.entered")
	setup := <-prepared
	err = setup.OnActivate(func(context.Context) error { t.Error("late activation ran"); return nil })
	close(metadata.resume)
	testcheck.ErrorIs(t, err, frame.ErrClosed, "late activation registration")
	testcheck.NoError(t, <-finished)
}

type retainedPayload [1 << 20]byte

func TestUnissuedHostRefusesClose(t *testing.T) {
	_, err := (framehost.Host{}).Close(t.Context())
	testcheck.ErrorIs(t, err, frame.ErrInvalid, "unissued Host admitted close")
}

func TestActivationsAdvanceOneGenerationSequence(t *testing.T) {
	host, err := framehost.New(context.Background(), framehost.Config{})
	testcheck.NoError(t, err)
	defer host.Close(context.Background())
	units := make([]frame.Unit, 0, 2)
	for _, id := range []frame.UnitID{"first", "second"} {
		units = append(units, frame.Unit{
			Declaration: frame.UnitDeclaration{ID: id, Profile: frame.NativeGo},
			Setup:       func(context.Context, frame.Setup) ([]frame.ExportValue, error) { return nil, nil },
		})
	}
	plugin, err := frame.Define(frame.Definition{Revision: framevalue.Hash([]byte("owner handles")), Units: units})
	testcheck.NoError(t, err)
	installed, err := host.Install(t.Context(), framehost.InstallationConfig{ID: "owner", Plugin: plugin, Enabled: true})
	testcheck.NoError(t, err)
	_, err = activate(t.Context(), host, unitRoot(installed.Unit("first")))
	testcheck.NoError(t, err)
	_, err = activate(t.Context(), host, unitRoot(installed.Unit("second")))
	testcheck.NoError(t, err)
	observations := host.Observations()
	if len(observations) != 2 || observations[0].Generation == observations[1].Generation {
		t.Fatalf("activations shared one generation: %#v", observations)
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
func (acceptedInstallations) Installations(context.Context) ([]framehost.InstallationRecord, error) {
	return nil, nil
}

type authorityProbeDriver struct {
	framehost.Driver
	called *bool
}

func (d authorityProbeDriver) Profile() frame.Profile {
	*d.called = true
	return "test.authority-admission"
}

type absentStore struct{}

func (absentStore) BindHost() (framehost.Admission, framehost.Durable) {
	return framehost.NewAdmission(), (*durableDouble)(nil)
}

func TestHostRejectsUnissuedAuthorityBeforeDriverCallbacks(t *testing.T) {
	for _, test := range []struct {
		name      string
		authority framehost.Authority
	}{
		{"unissued admission", framehost.Admission{}},
		{"nil authority pointer", (*durableDouble)(nil)},
		{"nil durable pointer", absentStore{}},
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
	state framehost.CommitState
	err   error
}

func (s resultStore) CommitInstallation(context.Context, framehost.InstallationChange) (framehost.CommitState, error) {
	return s.state, s.err
}
func (s resultStore) Installations(context.Context) ([]framehost.InstallationRecord, error) {
	return nil, nil
}

func TestInstallationReportsTheOriginalCommit(t *testing.T) {
	plugin, err := frame.Define(frame.Definition{Revision: framevalue.Hash([]byte("test")), Units: []frame.Unit{{Declaration: frame.UnitDeclaration{ID: "sample", Profile: frame.NativeGo}, Setup: func(context.Context, frame.Setup) ([]frame.ExportValue, error) { return nil, nil }}}})
	testcheck.NoError(t, err)
	observation := errors.New("storage returned a commit diagnostic")
	for _, state := range []framehost.CommitState{framehost.NotCommitted, framehost.CommitIndeterminate, framehost.Committed} {
		t.Run(string(state), func(t *testing.T) {
			host := testHost(t, framehost.Config{Authority: installationAuthority(resultStore{state, observation})})
			record, err := host.Install(t.Context(), framehost.InstallationConfig{ID: "sample", Plugin: plugin})
			if !errors.Is(err, observation) || framehost.InstallationConclusion(err) != state {
				t.Fatalf("state %s: %v", state, err)
			}
			testcheck.Equal(t, (record.ID != ""), (state == framehost.Committed), "only committed records may be returned")
		})
	}
}

type retirementDiagnostic struct {
	formats atomic.Int32
	reenter func()
}

func (e *retirementDiagnostic) Error() string {
	if e.formats.Add(1) == 1 {
		e.reenter()
	}
	return "original cleanup diagnostic"
}

func TestOnlyConfirmedInstanceExitAllowsSuccessor(t *testing.T) {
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
			var lifetime frame.Lifetime
			diagnostic := &retirementDiagnostic{}
			plugin := installNative(t, host, "successor", frame.Unit{
				Declaration: frame.UnitDeclaration{ID: "main", Profile: frame.NativeGo},
				Setup: func(_ context.Context, setup frame.Setup) ([]frame.ExportValue, error) {
					if prepares.Add(1) != 1 {
						successorID = setup.InstanceID()
						return nil, nil
					}
					originalID, lifetime = setup.InstanceID(), setup.Lifetime()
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
			root := frame.UnitRef{InstallationID: "successor", Release: plugin.Revision(), UnitID: "main"}
			var earlyErr error
			diagnostic.reenter = func() { _, earlyErr = activate(ctx, host, unitRoot(root)) }
			_, err = activate(ctx, host, unitRoot(root))
			testcheck.NoError(t, err)
			testcheck.NoError(t, host.RetireInstance(ctx, originalID))
			exit := lifetime.BeginClose(frame.ErrClosed)
			outcome, err := exit.Wait(ctx)
			if !errors.Is(earlyErr, framehost.ErrInUse) || prepares.Load() != 1 {
				t.Fatalf("diagnostic admitted an overlapping successor: prepares=%d error=%v", prepares.Load(), earlyErr)
			}
			if lateProof {
				if outcome.Released || !errors.Is(err, frame.ErrUnconfirmedRelease) {
					t.Fatalf("unconfirmed cleanup became exit proof: %+v, %v", outcome, err)
				}
				if _, err := activate(ctx, host, unitRoot(root)); !errors.Is(err, framehost.ErrInUse) || prepares.Load() != 1 {
					t.Fatalf("successor overlapped unconfirmed resources: prepares=%d error=%v", prepares.Load(), err)
				}
				testcheck.NoError(t, resource.ConfirmReleased(nil))
			} else if !outcome.Released || !errors.Is(err, frame.ErrCloseFailed) {
				t.Fatalf("original exit lost its conclusion: %+v, %v", outcome, err)
			}
			outcome, err = exit.WaitReleased(ctx)
			if !outcome.Released || !errors.Is(err, frame.ErrCloseFailed) {
				t.Fatalf("release lost its original error: %+v, %v", outcome, err)
			}
			_, successorErr := activate(ctx, host, unitRoot(root))
			if successorErr != nil || prepares.Load() != 2 || successorID == "" || successorID == originalID {
				t.Fatalf("confirmed exit still blocked its successor: prepares=%d successor=%q error=%v", prepares.Load(), successorID, successorErr)
			}
			testcheck.NoError(t, host.WaitInstanceRetired(ctx, originalID))
			testcheck.Equal(t, diagnostic.formats.Load(), int32(1), "retirement formatted the original error again")
			plan, err := activate(ctx, host, unitRoot(root))
			testcheck.NoError(t, err)
			current, err := plan.RootInstance()
			testcheck.NoError(t, err)
			if current != successorID || prepares.Load() != 2 {
				t.Fatalf("original retirement withdrew its successor: current=%q prepares=%d", current, prepares.Load())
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
	service, err := frame.NewContract[string]("diagnostics.output", "1")
	testcheck.NoError(t, err)
	testcheck.NoError(t, host.Register(service))
	cleanupFailure := errors.New("original connection still lacks termination evidence")
	var setup frame.Setup
	var cleanupCalls atomic.Int64
	plugin := installNative(t, host, "diagnostics", frame.Unit{
		Declaration: frame.UnitDeclaration{
			ID:      "main",
			Profile: frame.NativeGo,
			Exports: []frame.ExportDeclaration{{Name: "output", Contract: service.Ref()}},
		},
		Setup: func(_ context.Context, current frame.Setup) ([]frame.ExportValue, error) {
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
			return []frame.ExportValue{frame.Export("output", service).Value("value")}, nil
		},
	})
	_, err = activate(ctx, host, exportRoots(source("diagnostics", plugin, "main", "output", service.Ref())))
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

func TestInstanceObservationKeepsWhyPreparationFailed(t *testing.T) {
	ctx := testContext(t)
	host := testHost(t, framehost.Config{})
	failure := errors.New("original connection was refused")
	var connection frame.ResourceHandle
	plugin := installNative(t, host, "worker", frame.Unit{
		Declaration: frame.UnitDeclaration{ID: "main", Profile: frame.NativeGo},
		Setup: func(_ context.Context, setup frame.Setup) ([]frame.ExportValue, error) {
			var err error
			connection, err = setup.Own(frame.Resource{Name: "connection", Close: func(context.Context) (frame.ReleaseState, error) {
				return frame.ResourceUnconfirmed, nil
			}})
			return nil, errors.Join(err, failure)
		},
	})
	_, err := activate(ctx, host, unitRoot(frame.UnitRef{InstallationID: "worker", Release: plugin.Revision(), UnitID: "main"}))
	testcheck.ErrorIs(t, err, failure, "activation")
	observations := host.Observations()
	if len(observations) != 1 || observations[0].State == framehost.Ready || !errors.Is(observations[0].Failure, failure) {
		t.Fatalf("failed preparation lost its reason before its exit was confirmed: %+v", observations)
	}
	testcheck.NoError(t, connection.ConfirmReleased(nil))
}

type diagnosticUseOwner struct {
	id     string
	values []framevalue.Digest
	reads  int
}

func (o *diagnosticUseOwner) registration() framehost.UseOwner {
	return framehost.UseOwner{ID: o.id, Held: func(context.Context, frame.InstallationID) ([]framevalue.Digest, error) {
		o.reads++
		return o.values, nil
	}}
}

func TestRetainedDependenciesIdentifyTheirOriginalOwners(t *testing.T) {
	admission := framehost.NewAdmission()
	dependency := frame.ReleaseRef{InstallationID: "original", Release: framevalue.Hash([]byte("release"))}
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
			plugin := installNative(t, host, "original", frame.Unit{
				Declaration: frame.UnitDeclaration{ID: "main", Profile: frame.NativeGo},
				Setup: func(_ context.Context, setup frame.Setup) ([]frame.ExportValue, error) {
					grant = setup.(framehost.Setup).ScopeGrant()
					return nil, nil
				},
			})
			plan, err := host.Plan(ctx, unitRoot(frame.UnitRef{InstallationID: "original", Release: plugin.Revision(), UnitID: "main"}))
			testcheck.NoError(t, err)
			_, err = host.Activate(ctx, plan)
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
				testcheck.NoError(t, host.Disable(ctx, "original", nil))
			case "disable":
				records[0].Enabled = false
			case "remove":
				records = nil
			}
			store.setRecords(records...)
			testcheck.NoError(t, host.Restore(ctx, []*frame.Plugin{plugin}))
			testcheck.ErrorIs(t, host.Admission().ValidateScope(grant), framehost.ErrFenced, "restoration changed original revocation")
			_, err = host.Close(ctx)
			testcheck.NoError(t, err)
			testcheck.ErrorIs(t, host.Restore(ctx, []*frame.Plugin{plugin}), frame.ErrClosed, "closed host accepted restoration")
		})
	}
}
