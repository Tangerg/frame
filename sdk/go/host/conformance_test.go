package host_test

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

func TestCandidateProvenanceCannotCrossCaptureBoundaries(t *testing.T) {
	ctx := testContext(t)
	point, _ := framehost.NewPoint[string, func() string]("conformance.primary", "1")
	other, _ := framehost.NewPoint[string, func() string]("conformance.other", "1")
	var calls atomic.Int64
	makeHost := func() (framehost.Host, framehost.Snapshot) {
		host := testHost(t, framehost.Config{})
		testcheck.NoError(t, host.Register(point, other))
		plugin := installNative(t, host, "provider", framehost.Unit{
			Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo, Exports: []framehost.ExportDeclaration{{Name: "primary", Contract: point.Ref()}, {Name: "other", Contract: other.Ref()}}},
			Setup: func(context.Context, framehost.Setup) ([]framehost.ExportValue, error) {
				value := func() string { calls.Add(1); return "original" }
				return []framehost.ExportValue{framehost.Offer("primary", point).Value("primary", value), framehost.Offer("other", other).Value("other", value)}, nil
			},
		})
		_, err := host.Activate(ctx, source("provider", plugin, "main", "primary", point.Ref()))
		testcheck.NoError(t, err)
		snapshot, err := host.Snapshot(ctx, point.Ref(), other.Ref())
		testcheck.NoError(t, err)
		return host, snapshot
	}
	host, snapshot := makeHost()
	foreignHost, foreignSnapshot := makeHost()
	candidates, err := framehost.Candidates(snapshot, point)
	if err != nil || len(candidates) != 1 {
		t.Fatalf("original candidates: %v, %v", candidates, err)
	}
	otherCandidates, _ := framehost.Candidates(snapshot, other)
	foreignCandidates, _ := framehost.Candidates(foreignSnapshot, point)
	for _, test := range []struct {
		name      string
		candidate framehost.Candidate[string, func() string]
	}{
		{"forged zero candidate", framehost.Candidate[string, func() string]{}},
		{"another Point", otherCandidates[0]},
		{"another Host with the same source identities", foreignCandidates[0]},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, err := framehost.Select(snapshot, point, "consumer.first/1", test.candidate)
			testcheck.ErrorIs(t, err, frame.ErrContractMismatch, "foreign candidate accepted")
		})
	}
	selection, err := framehost.Select(snapshot, point, "consumer.first/1", candidates[0])
	testcheck.NoError(t, err)
	_, err = framehost.Capture(snapshot, framehost.SelectionRef{})
	testcheck.ErrorIs(t, err, frame.ErrInvalid, "forged selection accepted")
	_, err = framehost.Capture(foreignSnapshot, selection.Ref())
	testcheck.ErrorIs(t, err, frame.ErrInvalid, "foreign selection accepted")
	plan, err := framehost.Capture(snapshot, selection.Ref())
	testcheck.NoError(t, err)
	owner, scope := ownerAndScope(t, foreignHost)
	if use, err := foreignHost.Acquire(ctx, plan, framehost.UseConfig{Owner: owner, Scope: scope}); err == nil || use.Valid() {
		t.Fatalf("another Host admitted the original plan: %v, %v", use, err)
	}
	testcheck.NoError(t, host.Withdraw(ctx, candidates[0].ID()))
	fresh, err := host.Snapshot(ctx, point.Ref())
	testcheck.NoError(t, err)
	_, err = framehost.Select(fresh, point, "consumer.first/1", candidates[0])
	testcheck.ErrorIs(t, err, frame.ErrContractMismatch, "old publication crossed into a fresh snapshot")
	testcheck.Equal(t, calls.Load(), 0, "a rejected provenance dispatched a contribution")
}

func TestSameContributionKeyKeepsOldAndNewUsesDistinct(t *testing.T) {
	ctx := testContext(t)
	host := testHost(t, framehost.Config{})
	point, _ := framehost.NewPoint[string, func() string]("conformance.replaceable", "1")
	testcheck.NoError(t, host.Register(point))
	var instanceID string
	plugin := installNative(t, host, "provider", framehost.Unit{
		Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo, Exports: []framehost.ExportDeclaration{{Name: "value", Contract: point.Ref()}}},
		Setup: func(_ context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
			instanceID = setup.InstanceID()
			return []framehost.ExportValue{framehost.Offer("value", point).Value("old", func() string { return "old implementation" })}, nil
		},
	})
	_, err := host.Activate(ctx, source("provider", plugin, "main", "value", point.Ref()))
	testcheck.NoError(t, err)
	capture := func() (framehost.Candidate[string, func() string], framehost.Selection[string, func() string], framehost.BindingPlan) {
		snapshot, err := host.Snapshot(ctx, point.Ref())
		testcheck.NoError(t, err)
		candidates, err := framehost.Candidates(snapshot, point)
		if err != nil || len(candidates) != 1 {
			t.Fatalf("visible publication: %v, %v", candidates, err)
		}
		selection, err := framehost.Select(snapshot, point, "consumer.first/1", candidates[0])
		testcheck.NoError(t, err)
		plan, err := framehost.Capture(snapshot, selection.Ref())
		testcheck.NoError(t, err)
		return candidates[0], selection, plan
	}
	oldCandidate, oldSelection, oldPlan := capture()
	owner, scope := ownerAndScope(t, host)
	oldUse, err := host.Acquire(ctx, oldPlan, framehost.UseConfig{Owner: owner, Scope: scope})
	testcheck.NoError(t, err)
	testcheck.NoError(t, host.Withdraw(ctx, oldCandidate.ID()))
	publication, err := host.Publish(ctx, "replace-original-key", preparePublication(t, host, instanceID, framehost.Offer("value", point).Value("new", func() string { return "new implementation" })))
	testcheck.NoError(t, err)
	newCandidate, newSelection, newPlan := capture()
	if oldCandidate.Source() != newCandidate.Source() || oldCandidate.ID() == newCandidate.ID() || publication.ID != newCandidate.ID() {
		t.Fatalf("same key lost publication identity: old=%s new=%s publication=%+v", oldCandidate.ID(), newCandidate.ID(), publication)
	}
	if use, err := host.Acquire(ctx, oldPlan, framehost.UseConfig{Owner: owner, Scope: scope}); !errors.Is(err, framehost.ErrStaleBinding) || use.Valid() {
		t.Fatalf("old publication was newly admitted after republishing: %v, %v", use, err)
	}
	newUse, err := host.Acquire(ctx, newPlan, framehost.UseConfig{Owner: owner, Scope: scope})
	testcheck.NoError(t, err)
	read := func(use framehost.Use, selection framehost.Selection[string, func() string], want string) {
		t.Helper()
		testcheck.NoError(t, framehost.Borrow(ctx, use, selection, func(_ context.Context, values []func() string) error {
			if len(values) != 1 || values[0]() != want {
				t.Fatalf("Use changed its original publication: want %q", want)
			}
			return nil
		}))
	}
	read(oldUse, oldSelection, "old implementation")
	read(newUse, newSelection, "new implementation")
	_, err = oldUse.Close(ctx)
	testcheck.NoError(t, err)
	read(newUse, newSelection, "new implementation")
	testcheck.NoError(t, host.Withdraw(ctx, newCandidate.ID()))
	read(newUse, newSelection, "new implementation")
}

func TestUnresolvableGraphsDoNotStartOrPublishPartialInstances(t *testing.T) {
	for _, scenario := range []string{"required missing", "service ambiguous", "dependency cycle"} {
		t.Run(scenario, func(t *testing.T) {
			ctx := testContext(t)
			host := testHost(t, framehost.Config{})
			input, _ := framehost.NewContract[string]("conformance.input", "1")
			output, _ := framehost.NewContract[string]("conformance.output", "1")
			testcheck.NoError(t, host.Register(input, output))
			var setups atomic.Int64
			providerSetup := func(context.Context, framehost.Setup) ([]framehost.ExportValue, error) {
				setups.Add(1)
				return []framehost.ExportValue{framehost.Export("input", input).Value("value")}, nil
			}
			want := framehost.ErrUnavailable
			if scenario == "service ambiguous" {
				want = framehost.ErrAmbiguous
				for _, id := range []string{"left", "right"} {
					installNative(t, host, id, framehost.Unit{Declaration: framehost.UnitDeclaration{ID: "provider", Profile: framehost.NativeGo, Exports: []framehost.ExportDeclaration{{Name: "input", Contract: input.Ref()}}}, Setup: providerSetup})
				}
			}
			consumer := framehost.Unit{
				Declaration: framehost.UnitDeclaration{ID: "consumer", Profile: framehost.NativeGo, Imports: []framehost.ImportDeclaration{{Slot: "required-input", Contract: input.Ref()}}, Exports: []framehost.ExportDeclaration{{Name: "output", Contract: output.Ref()}}},
				Setup: func(context.Context, framehost.Setup) ([]framehost.ExportValue, error) {
					setups.Add(1)
					return []framehost.ExportValue{framehost.Export("output", output).Value("value")}, nil
				},
			}
			units := []framehost.Unit{consumer}
			if scenario == "dependency cycle" {
				want = framehost.ErrDependencyCycle
				units = append(units, framehost.Unit{Declaration: framehost.UnitDeclaration{ID: "provider", Profile: framehost.NativeGo, Imports: []framehost.ImportDeclaration{{Slot: "cycle-output", Contract: output.Ref()}}, Exports: []framehost.ExportDeclaration{{Name: "input", Contract: input.Ref()}}}, Setup: providerSetup})
			}
			plugin := installNative(t, host, "graph", units...)
			_, err := host.Activate(ctx, source("graph", plugin, "consumer", "output", output.Ref()))
			if !errors.Is(err, want) || !strings.Contains(err.Error(), "required-input") {
				t.Fatalf("graph rejection did not identify its cause and slot: %v", err)
			}
			if scenario == "dependency cycle" && (!strings.Contains(err.Error(), "graph/consumer") || !strings.Contains(err.Error(), "graph/provider")) {
				t.Fatalf("cycle diagnostic lost its actual path: %v", err)
			}
			if setups.Load() != 0 {
				t.Fatalf("invalid graph started %d units", setups.Load())
			}
			snapshot, err := host.Snapshot(ctx, input.Ref(), output.Ref())
			testcheck.NoError(t, err)
			for _, contract := range []framehost.ContractRef{input.Ref(), output.Ref()} {
				candidates, err := snapshot.Candidates(contract)
				if err != nil || len(candidates) != 0 {
					t.Fatalf("failed graph published partial exports: %v, %v", candidates, err)
				}
			}
		})
	}
}

func TestOneReleaseHasIndependentInstallationConfigurationAndLifetime(t *testing.T) {
	ctx := testContext(t)
	host := testHost(t, framehost.Config{})
	type value struct {
		configuration string
		instance      string
		installation  framehost.InstallationID
	}
	contract, _ := framehost.NewContract[value]("conformance.configured", "1")
	testcheck.NoError(t, host.Register(contract))
	released := map[framehost.InstallationID]chan struct{}{"left": make(chan struct{}), "right": make(chan struct{})}
	plugin, err := framehost.Define(framehost.Definition{Revision: framevalue.Hash([]byte("one immutable release")), Units: []framehost.Unit{{
		Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo, Exports: []framehost.ExportDeclaration{{Name: "value", Contract: contract.Ref()}}},
		Setup: func(_ context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
			id := setup.Binding().Source.InstallationID
			if _, err := setup.Cleanup("installation resource", func() error { close(released[id]); return nil }); err != nil {
				return nil, err
			}
			return []framehost.ExportValue{framehost.Export("value", contract).Value(value{configuration: string(setup.Configuration()), instance: setup.InstanceID(), installation: id})}, nil
		},
	}}})
	testcheck.NoError(t, err)
	owner, _ := ownerAndScope(t, host)
	type accepted struct {
		root    framehost.ExportRef
		binding framehost.BindingPlan
		scope   framehost.ScopeGrant
		use     framehost.Use
		value   value
	}
	acceptedByID := map[framehost.InstallationID]accepted{}
	for _, id := range []framehost.InstallationID{"left", "right"} {
		configuration := []byte(`{"label":"` + string(id) + `"}`)
		_, err := host.Install(ctx, framehost.InstallationConfig{ID: id, Plugin: plugin, Configuration: configuration, Enabled: true})
		testcheck.NoError(t, err)
		root := source(string(id), plugin, "main", "value", contract.Ref())
		binding, err := host.Activate(ctx, root)
		testcheck.NoError(t, err)
		scope, err := host.Admission().OpenScope(ctx, framehost.ScopeID("consumer:"+string(id)))
		testcheck.NoError(t, err)
		use, err := host.Acquire(ctx, binding, framehost.UseConfig{Owner: owner, Scope: scope})
		testcheck.NoError(t, err)
		var original value
		testcheck.NoError(t, framehost.BorrowExport(ctx, use, root, func(_ context.Context, actual value) error { original = actual; return nil }))
		if original.configuration != string(configuration) || original.installation != id {
			t.Fatalf("installation configuration or source was shared: %+v", original)
		}
		acceptedByID[id] = accepted{root, binding, scope, use, original}
	}
	left, right := acceptedByID["left"], acceptedByID["right"]
	if left.root.Release != right.root.Release || left.value.instance == right.value.instance || left.use.ID() == right.use.ID() {
		t.Fatal("installations did not share only their immutable release")
	}
	host.Admission().FenceScope(left.scope.ID())
	if err := host.ValidateUse(ctx, left.use); !errors.Is(err, framehost.ErrFenced) && !errors.Is(err, frame.ErrClosed) {
		t.Fatalf("fenced installation scope still authorized its Use: %v", err)
	}
	if use, err := host.Acquire(ctx, left.binding, framehost.UseConfig{Owner: owner, Scope: left.scope}); !errors.Is(err, framehost.ErrFenced) || use.Valid() {
		t.Fatalf("fenced scope admitted another Use: %v, %v", use, err)
	}
	_, err = left.use.Close(ctx)
	testcheck.NoError(t, err)
	testcheck.NoError(t, host.Uninstall(ctx, "left", nil))
	testcheck.Await(t, ctx, released["left"], "left installation did not release its original resource")
	select {
	case <-released["right"]:
		t.Fatal("left retirement released the right installation")
	default:
	}
	testcheck.NoError(t, framehost.BorrowExport(ctx, right.use, right.root, func(_ context.Context, actual value) error {
		testcheck.Equal(t, actual, right.value, "the independent right binding changed")
		return nil
	}))
	_, err = right.use.Close(ctx)
	testcheck.NoError(t, err)
	testcheck.NoError(t, host.Uninstall(ctx, "right", nil))
	testcheck.Await(t, ctx, released["right"], "right installation did not release independently")
}

func TestPluginDeclaredPointDoesNotCreateAnImplicitSetupDependency(t *testing.T) {
	ctx := testContext(t)
	host := testHost(t, framehost.Config{})
	point, err := framehost.NewPoint[string, func() string]("publisher.validators", "1")
	testcheck.NoError(t, err)
	testcheck.NoError(t, host.Register(point))
	var declarerSetups, contributorSetups, calls atomic.Int64
	installNative(t, host, "declaration-publisher", framehost.Unit{
		Declaration: framehost.UnitDeclaration{ID: "optional-runtime", Profile: framehost.NativeGo},
		Setup: func(context.Context, framehost.Setup) ([]framehost.ExportValue, error) {
			declarerSetups.Add(1)
			return nil, nil
		},
	})
	contributor := installNative(t, host, "independent-contributor", framehost.Unit{
		Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo, Exports: []framehost.ExportDeclaration{{Name: "validate", Contract: point.Ref()}}},
		Setup: func(context.Context, framehost.Setup) ([]framehost.ExportValue, error) {
			contributorSetups.Add(1)
			return []framehost.ExportValue{framehost.Offer("validate", point).Value("plain-text", func() string { calls.Add(1); return "valid" })}, nil
		},
	})
	_, err = host.Activate(ctx, source("independent-contributor", contributor, "main", "validate", point.Ref()))
	testcheck.NoError(t, err)
	snapshot, err := host.Snapshot(ctx, point.Ref())
	testcheck.NoError(t, err)
	candidates, err := framehost.Candidates(snapshot, point)
	if err != nil || len(candidates) != 1 {
		t.Fatalf("independent contribution: %v, %v", candidates, err)
	}
	selection, err := framehost.Select(snapshot, point, "application.validators/1", candidates...)
	testcheck.NoError(t, err)
	plan, err := framehost.Capture(snapshot, selection.Ref())
	testcheck.NoError(t, err)
	owner, scope := ownerAndScope(t, host)
	use, err := host.Acquire(ctx, plan, framehost.UseConfig{Owner: owner, Scope: scope})
	testcheck.NoError(t, err)
	testcheck.ErrorIs(t, host.Uninstall(ctx, "declaration-publisher", nil), nil, "contract reference invented a setup dependency")
	testcheck.NoError(t, framehost.Borrow(ctx, use, selection, func(_ context.Context, validators []func() string) error {
		testcheck.Equal(t, validators[0](), "valid", "independent contribution changed")
		return nil
	}))
	if declarerSetups.Load() != 0 || contributorSetups.Load() != 1 || calls.Load() != 1 {
		t.Fatalf("declaration ownership caused implicit execution: declarer=%d contributor=%d calls=%d", declarerSetups.Load(), contributorSetups.Load(), calls.Load())
	}
}

func TestConvenientAndExplicitUsesKeepTheSameAdmissionAndOutcome(t *testing.T) {
	ctx := testContext(t)
	host := testHost(t, framehost.Config{})
	point, _ := framehost.NewPoint[string, func() error]("conformance.operations", "1")
	testcheck.NoError(t, host.Register(point))
	unknown := errors.New("original mutation response was lost")
	var outcome error
	var calls, closed atomic.Int64
	plugin := installNative(t, host, "operation", framehost.Unit{
		Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo, Exports: []framehost.ExportDeclaration{{Name: "run", Contract: point.Ref()}}},
		Setup: func(context.Context, framehost.Setup) ([]framehost.ExportValue, error) {
			return []framehost.ExportValue{framehost.Offer("run", point).Value("operation", func() error { calls.Add(1); return outcome })}, nil
		},
	})
	_, err := host.Activate(ctx, source("operation", plugin, "main", "run", point.Ref()))
	testcheck.NoError(t, err)
	snapshot, err := host.Snapshot(ctx, point.Ref())
	testcheck.NoError(t, err)
	candidates, err := framehost.Candidates(snapshot, point)
	if err != nil || len(candidates) != 1 {
		t.Fatalf("operation candidates: %v, %v", candidates, err)
	}
	selection, err := framehost.Select(snapshot, point, "consumer.operation/1", candidates[0])
	testcheck.NoError(t, err)
	plan, err := framehost.Capture(snapshot, selection.Ref())
	testcheck.NoError(t, err)
	_, scope := ownerAndScope(t, host)
	var bindingIdentity framevalue.Digest
	var lastUse framehost.Use
	call := func(use framehost.Use) error {
		lastUse = use
		identity, err := use.Binding().Identity()
		if err != nil {
			return err
		}
		if !bindingIdentity.IsZero() && bindingIdentity != identity {
			t.Fatal("convenience path changed the original binding")
		}
		bindingIdentity = identity
		if _, err := use.Lifetime().Cleanup("returned resource", func() error { closed.Add(1); return nil }); err != nil {
			return err
		}
		return framehost.Borrow(ctx, use, selection, func(_ context.Context, values []func() error) error { return values[0]() })
	}
	paths := []struct {
		name string
		run  func() error
	}{
		{"WithUse", func() error { return host.WithUse(ctx, scope, plan, call) }},
		{"Acquire and Borrow", func() error {
			owner := frame.NewLifetime(context.Background())
			use, err := host.Acquire(ctx, plan, framehost.UseConfig{Owner: owner, Scope: scope})
			if err == nil {
				err = call(use)
			}
			_, closeErr := owner.Close(ctx)
			return errors.Join(err, closeErr)
		}},
	}
	for _, failure := range []error{nil, unknown} {
		outcome = failure
		for _, path := range paths {
			beforeCalls, beforeClosed := calls.Load(), closed.Load()
			err := path.run()
			if failure == nil && err != nil || failure != nil && !errors.Is(err, failure) {
				t.Fatalf("%s changed the original outcome: %v", path.name, err)
			}
			if calls.Load() != beforeCalls+1 || closed.Load() != beforeClosed+1 {
				t.Fatalf("%s retried business work or returned before resource exit", path.name)
			}
			if err := framehost.Borrow(ctx, lastUse, selection, func(context.Context, []func() error) error {
				t.Fatal("completed path leaked an unowned callable")
				return nil
			}); !errors.Is(err, frame.ErrClosed) {
				t.Fatalf("%s retained an open borrow: %v", path.name, err)
			}
		}
	}
	host.Admission().FenceScope(scope.ID())
	for _, path := range paths {
		if err := path.run(); !errors.Is(err, framehost.ErrFenced) {
			t.Fatalf("%s bypassed the original authorization: %v", path.name, err)
		}
	}
	scope, err = host.Admission().OpenScope(ctx, scope.ID())
	testcheck.NoError(t, err)
	testcheck.NoError(t, host.Withdraw(ctx, candidates[0].ID()))
	for _, path := range paths {
		if err := path.run(); !errors.Is(err, framehost.ErrStaleBinding) {
			t.Fatalf("%s bypassed the original capture: %v", path.name, err)
		}
	}
	if calls.Load() != 4 || closed.Load() != 4 {
		t.Fatalf("denied path executed or repeated cleanup: calls=%d closed=%d", calls.Load(), closed.Load())
	}
}

func TestBorrowedHandlerCanRequestItsOwnDisableOrReplacementWithoutWaitingOnItself(t *testing.T) {
	for _, action := range []string{"disable", "replace"} {
		t.Run(action, func(t *testing.T) {
			ctx := testContext(t)
			host := testHost(t, framehost.Config{})
			contract, _ := framehost.NewContract[func(context.Context) error]("conformance.self-change", "1")
			testcheck.NoError(t, host.Register(contract))
			var plugin *framehost.Plugin
			var calls, closes atomic.Int64
			change := func(ctx context.Context) error {
				if action == "disable" {
					return host.Disable(ctx, "self", nil)
				}
				return host.Replace(ctx, "self", plugin, []byte("reconfigured"), nil)
			}
			plugin = installNative(t, host, "self", framehost.Unit{
				Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo, Exports: []framehost.ExportDeclaration{{Name: "change", Contract: contract.Ref()}}},
				Setup: func(_ context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
					if _, err := setup.Cleanup("original provider", func() error { closes.Add(1); return nil }); err != nil {
						return nil, err
					}
					return []framehost.ExportValue{framehost.Export("change", contract).Value(func(ctx context.Context) error { calls.Add(1); return change(ctx) })}, nil
				},
			})
			root := source("self", plugin, "main", "change", contract.Ref())
			plan, err := host.Plan(ctx, root)
			testcheck.NoError(t, err)
			owner, scope := ownerAndScope(t, host)
			use, err := host.Acquire(ctx, plan, framehost.UseConfig{Owner: owner, Scope: scope})
			testcheck.NoError(t, err)
			err = framehost.BorrowExport(ctx, use, root, func(callbackCtx context.Context, request func(context.Context) error) error {
				err := request(callbackCtx)
				testcheck.Equal(t, closes.Load(), 0, "self change closed the provider before its original borrow returned")
				return err
			})
			if action == "disable" && err != nil || action == "replace" && !errors.Is(err, framehost.ErrInUse) {
				t.Fatalf("self change waited for its own Use instead of accepting disable or refusing replacement: %v", err)
			}
			testcheck.Equal(t, calls.Load(), 1, "self change replayed the original handler")
			_, err = use.Close(ctx)
			testcheck.NoError(t, err)
			testcheck.ErrorIs(t, change(ctx), nil, "same change did not succeed after the original Use exited")
			testcheck.NoError(t, host.WaitRetired(ctx, "self"))
			if closes.Load() != 1 {
				t.Fatalf("original provider exit count=%d", closes.Load())
			}
		})
	}
}

func TestScopedStartSharesOnlyTheOriginalGrantAndFinalStop(t *testing.T) {
	ctx := testContext(t)
	host := testHost(t, framehost.Config{})
	var starts, stops atomic.Int32
	unit := framehost.Unit{Declaration: framehost.UnitDeclaration{ID: "watcher", Profile: framehost.NativeGo},
		Setup: func(_ context.Context, s framehost.Setup) ([]framehost.ExportValue, error) {
			if s.ScopeGrant().ID() != "tenant-a" {
				return nil, errors.New("unexpected execution scope")
			}
			_, err := s.Cleanup("index", func() error { stops.Add(1); return nil })
			if err != nil {
				return nil, err
			}
			return nil, s.OnActivate(func(context.Context) error { starts.Add(1); return nil })
		},
	}
	plugin, err := framehost.Define(framehost.Definition{Revision: framevalue.Hash([]byte("one")), Units: []framehost.Unit{unit}})
	testcheck.NoError(t, err)
	id := framehost.InstallationID(strings.Repeat("x", frame.MaxNameBytes))
	installed, err := host.Install(ctx, framehost.InstallationConfig{ID: id, Plugin: plugin, Enabled: true})
	testcheck.NoError(t, err)
	host.Admission().FenceScope(framehost.ScopeID(id))
	a, err := host.Admission().OpenScope(ctx, "tenant-a")
	testcheck.NoError(t, err)
	b, err := host.Admission().OpenScope(ctx, "tenant-b")
	testcheck.NoError(t, err)
	root := installed.Unit("watcher")
	first, err := host.StartUnit(ctx, a, root)
	testcheck.NoError(t, err)
	_, err = host.StartUnit(ctx, b, root)
	testcheck.ErrorIs(t, err, framehost.ErrFenced, "another scope reused the original runtime")
	second, err := host.StartUnit(ctx, a, root)
	testcheck.NoError(t, err)
	if first.ID() != second.ID() || starts.Load() != 1 {
		t.Fatal("duplicate start")
	}
	testcheck.NoError(t, first.Stop(ctx))
	testcheck.Equal(t, stops.Load(), 0, "closing the first handle stopped its sibling")
	testcheck.NoError(t, second.Stop(ctx))
	testcheck.NoError(t, second.Stop(ctx))
	if stops.Load() != 1 {
		t.Fatalf("stops=%d", stops.Load())
	}
	third, err := host.StartUnit(ctx, a, root)
	testcheck.NoError(t, err)
	testcheck.NoError(t, host.Disable(ctx, id, nil))
	testcheck.ErrorIs(t, host.WaitInstanceRetired(ctx, third.ID()), nil, "unclosed start handle blocked disable")
	testcheck.NoError(t, third.Stop(ctx))
}

func TestRejectedUseNeverPreparesCode(t *testing.T) {
	ctx := testContext(t)
	host := testHost(t, framehost.Config{})
	var prepares atomic.Int32
	p := installNative(t, host, "watcher", framehost.Unit{Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo}, Setup: func(context.Context, framehost.Setup) ([]framehost.ExportValue, error) {
		prepares.Add(1)
		return nil, nil
	}})
	root := framehost.UnitRef{InstallationID: "watcher", Release: p.Revision(), UnitID: "main"}
	plan, err := host.PlanUnit(ctx, "", root, nil)
	testcheck.NoError(t, err)

	owner, grant := ownerAndScope(t, host)
	for _, cfg := range []framehost.UseConfig{{Owner: owner}, {Scope: grant}} {
		_, err := host.Acquire(ctx, plan, cfg)
		testcheck.Error(t, err, "plan admitted")
		_, err = host.AcquireRecord(ctx, "", "unknown-task", cfg)
		testcheck.Error(t, err, "restore admitted")
	}
	good, err := host.Acquire(ctx, plan, framehost.UseConfig{Owner: owner, Scope: grant})
	testcheck.NoError(t, err)
	short, cancel := context.WithTimeout(ctx, time.Millisecond)
	if _, err := good.WaitRetired(short); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	cancel()
	testcheck.ErrorIs(t, host.ValidateUse(ctx, good), nil, "waiting closed the live use")
	_, err = host.Acquire(ctx, plan, framehost.UseConfig{Owner: good.Lifetime(), Scope: grant})
	testcheck.ErrorIs(t, err, frame.ErrInvalid, "root admission accepted a Use lifetime without its parent grant")
	_, err = good.Close(ctx)
	testcheck.NoError(t, err)
	testcheck.Equal(t, prepares.Load(), 1, "rejected preparation executed")
}

func TestRevocationDuringPrepareRefusesActivation(t *testing.T) {
	ctx := testContext(t)
	host := testHost(t, framehost.Config{})
	preparing := make(chan struct{})
	var activated atomic.Bool
	p := installNative(t, host, "slow", framehost.Unit{Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo}, Setup: func(ctx context.Context, s framehost.Setup) ([]framehost.ExportValue, error) {
		if err := s.OnActivate(func(context.Context) error { activated.Store(true); return nil }); err != nil {
			return nil, err
		}
		close(preparing)
		<-ctx.Done()
		return nil, context.Cause(ctx)
	}})
	owner, grant := ownerAndScope(t, host)
	done := make(chan error, 1)
	go func() {
		_, err := host.AcquireUnit(ctx, "", framehost.UnitRef{InstallationID: "slow", Release: p.Revision(), UnitID: "main"}, framehost.UseConfig{Owner: owner, Scope: grant})
		done <- err
	}()
	testcheck.Await(t, ctx, preparing, "preparing")
	host.Admission().FenceScope(grant.ID())
	select {
	case err := <-done:
		testcheck.Error(t, err, "revoked activation published")
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if activated.Load() {
		t.Fatal("revocation ran OnActivate")
	}
}

func TestOptionalAbsenceRequiresTheDeclaredContract(t *testing.T) {
	ctx := testContext(t)
	host := testHost(t, framehost.Config{})
	files, _ := framehost.NewContract[string]("files", "1")
	count, _ := framehost.NewContract[int]("count", "1")
	testcheck.NoError(t, host.Register(files, count))
	absent := framehost.Optional("source", files)
	foreign := framehost.Optional("source", count)
	u := framehost.Unit{
		Declaration: framehost.UnitDeclaration{
			ID: "main", Profile: framehost.NativeGo,
			Imports: []framehost.ImportDeclaration{absent.Declaration()},
		},
		Setup: func(_ context.Context, s framehost.Setup) ([]framehost.ExportValue, error) {
			if _, ok, err := absent.Get(s); ok || err != nil {
				return nil, errors.New("valid absence was rejected")
			}
			if _, ok, err := foreign.Get(s); ok || !errors.Is(err, frame.ErrContractMismatch) {
				return nil, errors.New("wrong contract admitted")
			}
			return nil, nil
		},
	}
	p := installNative(t, host, "optional", u)
	_, err := host.ActivateUnit(ctx, "", framehost.UnitRef{InstallationID: "optional", Release: p.Revision(), UnitID: "main"})
	testcheck.NoError(t, err)
}

func TestCapturedConsumerCannotLendItsProvidersStartGrant(t *testing.T) {
	ctx := testContext(t)
	host := testHost(t, framehost.Config{})
	service, err := framehost.NewContract[string]("private.service", "1")
	testcheck.NoError(t, err)
	point, err := framehost.NewPoint[string, string]("public.point", "1")
	testcheck.NoError(t, err)
	testcheck.NoError(t, host.Register(service, point))
	provide := framehost.Export("value", service)
	need := framehost.Required("value", service)
	offer := framehost.Offer("entry", point)
	plugin := installNative(t, host, "tenant",
		framehost.Unit{
			Declaration: framehost.UnitDeclaration{
				ID: "provider", Profile: framehost.NativeGo,
				Exports: []framehost.ExportDeclaration{provide.Declaration()},
			},
			Setup: func(_ context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
				return []framehost.ExportValue{provide.Value(string(setup.ScopeGrant().ID()))}, nil
			},
		},
		framehost.Unit{
			Declaration: framehost.UnitDeclaration{
				ID: "consumer", Profile: framehost.NativeGo,
				Imports: []framehost.ImportDeclaration{need.Declaration()},
				Exports: []framehost.ExportDeclaration{offer.Declaration()},
			},
			Setup: func(_ context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
				value, err := need.Get(setup)
				return []framehost.ExportValue{offer.Value("entry", value)}, err
			},
		})
	a, err := host.Admission().OpenScope(ctx, "tenant-a")
	testcheck.NoError(t, err)
	b, err := host.Admission().OpenScope(ctx, "tenant-b")
	testcheck.NoError(t, err)
	_, err = host.StartUnit(ctx, a, source("tenant", plugin, "provider", "value", service.Ref()).UnitRef)
	testcheck.NoError(t, err)
	owner := frame.NewLifetime(ctx)
	defer owner.Close(ctx)
	consumer := source("tenant", plugin, "consumer", "entry", point.Ref())
	use, err := host.AcquireUnit(ctx, "", consumer.UnitRef, framehost.UseConfig{Owner: owner, Scope: a})
	testcheck.NoError(t, err)
	_, err = use.Close(ctx)
	testcheck.NoError(t, err)

	snapshot, err := host.Snapshot(ctx, point.Ref())
	testcheck.NoError(t, err)
	members, err := framehost.Candidates(snapshot, point)
	testcheck.NoError(t, err)
	selected, err := framehost.Select(snapshot, point, "all", members...)
	testcheck.NoError(t, err)
	plan, err := framehost.Capture(snapshot, selected.Ref())
	testcheck.NoError(t, err)
	original, err := host.Acquire(ctx, plan, framehost.UseConfig{Owner: owner, Scope: a})
	testcheck.NoError(t, err)
	testcheck.NoError(t, framehost.BorrowExport(ctx, original, consumer, func(_ context.Context, value string) error {
		testcheck.Equal(t, value, "tenant-a", "provider grant")
		return nil
	}))
	other, err := host.Acquire(ctx, plan, framehost.UseConfig{Owner: owner, Scope: b})
	if other.Valid() || !errors.Is(err, framehost.ErrFenced) {
		t.Fatalf("another tenant acquired the scoped provider through a captured consumer: use=%v err=%v", other.Valid(), err)
	}
}
