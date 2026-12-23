package host_test

import (
	"bytes"
	"context"
	json "encoding/json/v2"
	"errors"
	"slices"
	"sync"
	"testing"

	"github.com/Tangerg/frame/internal/testcheck"
	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/sdk/go"
	"github.com/Tangerg/frame/sdk/go/value"
)

func TestDefinitionValidatesExplicitProviders(t *testing.T) {
	service, _ := frame.NewContract[string]("example.explicit", "1")
	point, _ := frame.NewPoint[string, string]("example.explicit.point", "1")
	provider := frame.ExportRef{InstallationID: "provider", Release: value.Hash([]byte("provider")), UnitID: "main", Export: "value", Contract: service.Ref()}
	other := provider
	other.Export = "other"
	member := provider
	member.Contract = point.Ref()
	otherMember := member
	otherMember.Export = "other"
	for _, test := range []struct {
		name     string
		contract frame.ContractRef
		optional bool
		fixed    []frame.ExportRef
		valid    bool
	}{
		{name: "unresolved", contract: service.Ref(), valid: true},
		{name: "required empty", contract: service.Ref(), fixed: []frame.ExportRef{}},
		{name: "optional empty", contract: service.Ref(), optional: true, fixed: []frame.ExportRef{}, valid: true},
		{name: "service", contract: service.Ref(), fixed: []frame.ExportRef{provider}, valid: true},
		{name: "service multiple", contract: service.Ref(), fixed: []frame.ExportRef{provider, other}},
		{name: "service duplicate", contract: service.Ref(), fixed: []frame.ExportRef{provider, provider}},
		{name: "point duplicate", contract: point.Ref(), fixed: []frame.ExportRef{member, member}},
		{name: "point multiple", contract: point.Ref(), fixed: []frame.ExportRef{member, otherMember}, valid: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			plugin, err := frame.Define(frame.Definition{
				Revision: value.Hash([]byte(test.name)),
				Units: []frame.Unit{{
					Declaration: frame.UnitDeclaration{ID: "consumer", Profile: frame.NativeGo, Imports: []frame.ImportDeclaration{{Slot: "input", Contract: test.contract, Optional: test.optional, Fixed: test.fixed}}},
					Setup: func(context.Context, frame.Setup) ([]frame.ExportValue, error) {
						t.Fatal("definition started plugin code")
						return nil, nil
					},
				}},
			})
			if test.valid {
				if plugin == nil || err != nil {
					t.Fatalf("valid import rejected: %v", err)
				}
			} else if plugin != nil || !errors.Is(err, frame.ErrInvalid) {
				t.Fatalf("invalid explicit import constructed: plugin=%v, err=%v", plugin, err)
			}
		})
	}
}

func TestFixedImportSurvivesDeclarationRoundTripOnlyOnItsSlot(t *testing.T) {
	contract, err := frame.NewContract[string]("example.file", "1")
	testcheck.NoError(t, err)
	provider := frame.ExportRef{InstallationID: "provider", Release: value.Hash([]byte("release")), UnitID: "main", Export: "read", Contract: contract.Ref()}
	unit := frame.UnitDeclaration{ID: "worker", Profile: frame.NativeGo, Imports: []frame.ImportDeclaration{
		{Slot: "auto", Contract: contract.Ref(), Optional: true},
		{Slot: "absent", Contract: contract.Ref(), Optional: true, Fixed: []frame.ExportRef{}},
		{Slot: "file", Contract: contract.Ref(), Fixed: []frame.ExportRef{provider}},
	}}
	copy := unit.Clone()
	copy.Imports[2].Fixed[0].Export = "other"
	wire, err := json.Marshal(unit)
	testcheck.NoError(t, err)
	var decoded frame.UnitDeclaration
	testcheck.NoError(t, value.DecodeValue(wire, &decoded, "unit"))
	testcheck.NoError(t, decoded.Validate())
	if decoded.Imports[0].Fixed != nil || decoded.Imports[1].Fixed == nil || len(decoded.Imports[1].Fixed) != 0 || len(decoded.Imports[2].Fixed) != 1 || decoded.Imports[2].Fixed[0] != provider {
		t.Fatalf("unit lost its original import wiring: %s", wire)
	}
	pinned, err := json.Marshal(decoded.Imports[1])
	testcheck.NoError(t, err)
	var portable frame.ImportRequirement
	if err := value.DecodeValue(pinned, &portable, "package import"); err == nil {
		t.Fatalf("package import accepted Host wiring: %s", pinned)
	}
	ref := frame.UnitRef{InstallationID: "consumer", Release: provider.Release, UnitID: unit.ID}
	record := framehost.BindingSnapshot{UnitRoots: []frame.UnitRef{ref}, Units: []framehost.UnitBinding{{Source: ref, Configuration: value.Hash([]byte("{}")), Imports: []framehost.ImportBinding{{ImportRequirement: decoded.Imports[1].ImportRequirement, Providers: []frame.ExportRef{}}}}}}
	retained, err := record.Canonical()
	testcheck.NoError(t, err)
	if bytes.Contains(retained.Bytes(), []byte(`"fixed"`)) {
		t.Fatalf("retained setup leaked declaration wiring: %s", retained.String())
	}
	_, err = framehost.ParseBinding(retained.Bytes())
	testcheck.NoError(t, err)
}

func TestCanonicalBindingRetainsSharedProviderIdentity(t *testing.T) {
	must := func(err error) {
		t.Helper()
		testcheck.NoError(t, err)
	}
	ctx := testContext(t)
	var accepted framehost.BindingSnapshot
	host := testHost(t, framehost.Config{ReadAcceptedBinding: func(context.Context, string, framehost.ScopeGrant) (framehost.BindingSnapshot, error) {
		return accepted, nil
	}})
	a, err := frame.NewContract[string]("a", "1")
	must(err)
	z, err := frame.NewContract[string]("z", "1")
	must(err)
	middle, err := frame.NewContract[string]("middle", "1")
	must(err)
	point, err := frame.NewPoint[string, string]("points", "1")
	must(err)
	must(host.Register(a, z, middle, point))
	install := func(id string, unit frame.Unit) framehost.InstallationRecord {
		p, e := frame.Define(frame.Definition{Revision: value.Hash([]byte(id)), Units: []frame.Unit{unit}})
		must(e)
		r, e := host.Install(ctx, framehost.InstallationConfig{ID: frame.InstallationID(id), Plugin: p, Enabled: true})
		must(e)
		return r
	}
	source := func(r framehost.InstallationRecord, name string, c frame.ContractRef) frame.ExportRef {
		return frame.ExportRef{InstallationID: r.ID, Release: r.Release, UnitID: "main", Export: name, Contract: c}
	}
	ar := install("a", frame.Unit{Declaration: frame.UnitDeclaration{ID: "main", Profile: frame.NativeGo, Exports: []frame.ExportDeclaration{{Name: "a", Contract: a.Ref()}}}, Setup: func(context.Context, frame.Setup) ([]frame.ExportValue, error) {
		return []frame.ExportValue{frame.Export("a", a).Value("a")}, nil
	}})
	zr := install("z", frame.Unit{Declaration: frame.UnitDeclaration{ID: "main", Profile: frame.NativeGo, Exports: []frame.ExportDeclaration{{Name: "z", Contract: z.Ref()}}}, Setup: func(context.Context, frame.Setup) ([]frame.ExportValue, error) {
		return []frame.ExportValue{frame.Export("z", z).Value("z")}, nil
	}})
	mr := install("middle", frame.Unit{Declaration: frame.UnitDeclaration{ID: "main", Profile: frame.NativeGo, Imports: []frame.ImportDeclaration{{Slot: "z", Contract: z.Ref(), Fixed: []frame.ExportRef{source(zr, "z", z.Ref())}}, {Slot: "a", Contract: a.Ref(), Fixed: []frame.ExportRef{source(ar, "a", a.Ref())}}}, Exports: []frame.ExportDeclaration{{Name: "middle", Contract: middle.Ref()}}}, Setup: func(context.Context, frame.Setup) ([]frame.ExportValue, error) {
		return []frame.ExportValue{frame.Export("middle", middle).Value("middle")}, nil
	}})
	makePoint := func(id string) framehost.InstallationRecord {
		return install(id, frame.Unit{Declaration: frame.UnitDeclaration{ID: "main", Profile: frame.NativeGo, Imports: []frame.ImportDeclaration{{Slot: "middle", Contract: middle.Ref(), Fixed: []frame.ExportRef{source(mr, "middle", middle.Ref())}}}, Exports: []frame.ExportDeclaration{{Name: "point", Contract: point.Ref()}}}, Setup: func(context.Context, frame.Setup) ([]frame.ExportValue, error) {
			return []frame.ExportValue{frame.Offer("point", point).Value(id, id)}, nil
		}})
	}
	first := makePoint("first")
	second := makePoint("second")
	_, err = activate(ctx, host, exportRoots(source(first, "point", point.Ref())))
	must(err)
	plan, err := host.Plan(ctx, exportRoots(source(second, "point", point.Ref())))
	must(err)
	original, err := plan.Snapshot()
	must(err)
	encoded, err := original.Canonical()
	must(err)
	accepted, err = framehost.ParseBinding(encoded.Bytes())
	must(err)
	id1, err := original.Identity()
	must(err)
	id2, err := accepted.Identity()
	must(err)
	testcheck.Equal(t, id1, id2, "canonical serialization changed binding identity")
	owner, scope := ownerAndScope(t, host)
	use, err := host.AcquireRecord(ctx, "", "saved", framehost.UseConfig{Owner: owner, Scope: scope})
	must(err)
	restored, err := use.Binding().Canonical()
	must(err)
	testcheck.Equal(t, restored, encoded, "preparing the saved graph changed its routing evidence")
	snapshot, err := host.Snapshot(ctx, "", point.Ref())
	must(err)
	candidates, err := framehost.Candidates(snapshot, point)
	must(err)
	selected, err := framehost.Select(snapshot, point, "all", candidates...)
	must(err)
	captured, err := framehost.Capture(snapshot, selected.Ref())
	if len(candidates) != 2 || err != nil {
		t.Fatalf("canonical shared binding was rejected: members=%d error=%v", len(candidates), err)
	}
	projection, err := captured.Snapshot()
	must(err)
	captureID, err := projection.Identity()
	must(err)
	// Identity checks the shape the Host derived; preparation also needs each
	// provider before its consumers.
	for _, derived := range []framehost.BindingSnapshot{original, projection} {
		ordered := make(map[frame.UnitRef]bool)
		for _, unit := range derived.Units {
			for _, slot := range unit.Imports {
				for _, provider := range slot.Providers {
					if !ordered[provider.UnitRef] {
						t.Fatalf("%s precedes its provider %s", unit.Source, provider.UnitRef)
					}
				}
			}
			ordered[unit.Source] = true
		}
	}
	for _, exposed := range []framehost.BindingSnapshot{accepted, original, use.Binding(), projection} {
		exposed.Roots[0] = frame.ExportRef{}
		for _, unit := range exposed.Units {
			for _, slot := range unit.Imports {
				slot.Providers[0] = frame.ExportRef{}
			}
		}
	}
	restored, err = use.Binding().Canonical()
	must(err)
	testcheck.Equal(t, restored, encoded, "mutating a business record or public binding changed an acquired Use")
	again, err := framehost.Capture(snapshot, selected.Ref())
	must(err)
	for _, check := range []framehost.BindingPlan{captured, again} {
		binding, err := check.Snapshot()
		must(err)
		id, err := binding.Identity()
		must(err)
		testcheck.Equal(t, id, captureID, "mutating a public binding changed a captured provider")
	}
	_, err = use.Close(ctx)
	must(err)
}

func TestBindingIdentitySurvivesPublicJSONRoundTrip(t *testing.T) {
	host := testHost(t, framehost.Config{})
	service, err := frame.NewContract[string]("binding.text", "1")
	testcheck.NoError(t, err)
	testcheck.NoError(t, host.Register(service))
	plugin := installNative(t, host, "provider", frame.Unit{
		Declaration: frame.UnitDeclaration{ID: "main", Profile: frame.NativeGo, Exports: []frame.ExportDeclaration{{Name: "text", Contract: service.Ref()}}},
		Setup: func(context.Context, frame.Setup) ([]frame.ExportValue, error) {
			return []frame.ExportValue{frame.Export("text", service).Value("value")}, nil
		},
	})
	plan, err := host.Plan(t.Context(), exportRoots(source("provider", plugin, "main", "text", service.Ref())))
	testcheck.NoError(t, err)
	original, err := plan.Snapshot()
	testcheck.NoError(t, err)
	before, err := original.Identity()
	testcheck.NoError(t, err)
	for _, unitRoots := range [][]frame.UnitRef{nil, {}} {
		original.UnitRoots = unitRoots
		encoded, err := value.EncodeJSON(original)
		testcheck.NoError(t, err)
		decoded, err := framehost.ParseBinding(encoded.Bytes())
		testcheck.NoError(t, err)
		after, err := decoded.Identity()
		testcheck.NoError(t, err)
		if before != after {
			t.Fatalf("public serialization changed binding identity: before=%s, after=%s", before, after)
		}
	}
}

func TestCaptureRequiresOneExecutionForEachRootUnit(t *testing.T) {
	ctx := t.Context()
	contract, err := frame.NewDescriptorContract[string]("binding.realms", "1", []byte(`{"protocol":"realm"}`))
	testcheck.NoError(t, err)
	driver := realmValueDriver{contract: contract, bound: true}
	host := testHost(t, framehost.Config{Drivers: []framehost.Driver{driver}})
	testcheck.NoError(t, host.Register(contract))
	plugin := installNative(t, host, "provider", frame.Unit{Declaration: frame.UnitDeclaration{
		ID: "main", Profile: driver.Profile(),
		Exports: []frame.ExportDeclaration{frame.Export("value", contract).Declaration()},
	}})
	root := source("provider", plugin, "main", "value", contract.Ref())
	for _, realm := range []framehost.RealmID{"first", "second"} {
		_, err := activate(ctx, host, framehost.PlanRequest{Realm: realm, Roots: []frame.ExportRef{root}})
		testcheck.NoError(t, err)
	}
	snapshot, err := host.Snapshot(ctx, "", contract.Ref())
	testcheck.NoError(t, err)
	candidates, err := snapshot.Candidates(contract.Ref())
	testcheck.NoError(t, err)
	if len(candidates) != 2 || candidates[0].InstanceID() == candidates[1].InstanceID() {
		t.Fatal("snapshot lost a portable instance")
	}
	selection, err := framehost.SelectRefs(snapshot, contract.Ref(), "all", candidates...)
	testcheck.NoError(t, err)
	_, err = framehost.Capture(snapshot, selection)
	testcheck.ErrorIs(t, err, framehost.ErrAmbiguous, "one root address admitted two executions")
}

func TestBindingIdentityIncludesSelectionBoundaries(t *testing.T) {
	f := newSelectionHandles(t)
	candidates, err := framehost.Candidates(f.snapshot, f.point)
	testcheck.NoError(t, err)
	identity := func(split int) value.Digest {
		first, err := framehost.Select(f.snapshot, f.point, "primary", candidates[:split]...)
		testcheck.NoError(t, err)
		rest, err := framehost.Select(f.snapshot, f.point, "remaining", candidates[split:]...)
		testcheck.NoError(t, err)
		plan, err := framehost.Capture(f.snapshot, first.Ref(), rest.Ref())
		testcheck.NoError(t, err)
		binding, err := plan.Snapshot()
		testcheck.NoError(t, err)
		digest, err := binding.Identity()
		testcheck.NoError(t, err)
		return digest
	}
	original := identity(1)
	if identity(0) == original || identity(2) == original || identity(1) != original {
		t.Fatal("binding identity must distinguish which rule selected each root")
	}
}

func TestBorrowKeepsCapturedGroupsAndExactContracts(t *testing.T) {
	f := newSelectionHandles(t)
	ctx := t.Context()
	candidates, err := framehost.Candidates(f.snapshot, f.point)
	testcheck.NoError(t, err)
	selectGroup := func(members ...framehost.Candidate[string, string]) framehost.Selection[string, string] {
		selection, err := framehost.Select(f.snapshot, f.point, "original", members...)
		testcheck.NoError(t, err)
		return selection
	}
	both := selectGroup(candidates[1], candidates[0])
	empty := selectGroup()
	first := f.selections[0]
	plan, err := framehost.Capture(f.snapshot, both.Ref(), empty.Ref(), first.Ref())
	testcheck.NoError(t, err)
	_, scope := ownerAndScope(t, f.host)
	testcheck.NoError(t, f.host.WithUse(ctx, scope, plan, func(use framehost.Use) error {
		check := func(selection framehost.Selection[string, string], want ...string) {
			t.Helper()
			testcheck.NoError(t, framehost.Borrow(ctx, use, selection, func(_ context.Context, values []string) error {
				if !slices.Equal(values, want) {
					t.Errorf("borrowed %q, want %q", values, want)
				}
				return nil
			}))
		}
		check(both, "second", "first")
		check(empty)
		check(first, "first")
		err := framehost.Borrow(ctx, use, selectGroup(candidates[0]), func(context.Context, []string) error { return nil })
		testcheck.ErrorIs(t, err, frame.ErrContractMismatch, "a new selection replaced the original handle")
		wrong := f.sources[0]
		wrong.Contract.Version = "2"
		err = framehost.BorrowExport(ctx, use, wrong, func(context.Context, string) error { return nil })
		testcheck.ErrorIs(t, err, frame.ErrContractMismatch, "the export name bypassed its contract")
		return nil
	}))
}

func TestCapturedBindingReconstructionUsesOriginalInstanceRealms(t *testing.T) {
	direct, shared, transitive := []string(nil), []string{"consumer"}, []string{"middle", "consumer"}
	for _, test := range []struct {
		name       string
		consumers  []string
		realmBound bool
		realm      framehost.RealmID
	}{
		{"direct/shared execution/original", direct, false, "original-realm"},
		{"direct/realm execution/another", direct, true, "another-realm"},
		{"consumer/realm execution/original", shared, true, "original-realm"},
		{"consumer/shared execution/another", shared, false, "another-realm"},
		{"transitive/realm execution/another", transitive, true, "another-realm"},
	} {
		realmBound, realm := test.realmBound, test.realm
		t.Run(test.name, func(t *testing.T) {
			ctx := testContext(t)
			descriptor := []byte(`{"protocol":"original-realm-reconstruction"}`)
			contract, err := frame.NewDescriptorContract[string]("binding.reconstruction", "1", descriptor)
			testcheck.NoError(t, err)
			driver := &countedRealmValueDriver{realmValueDriver: realmValueDriver{contract: contract, bound: realmBound}}
			var accepted framehost.BindingSnapshot
			host := testHost(t, framehost.Config{Drivers: []framehost.Driver{driver}, ReadAcceptedBinding: func(context.Context, string, framehost.ScopeGrant) (framehost.BindingSnapshot, error) {
				return accepted.Clone(), nil
			}})
			testcheck.NoError(t, host.Register(contract))
			provider := installNative(t, host, "provider", frame.Unit{Declaration: frame.UnitDeclaration{ID: "main", Profile: driver.Profile(), Exports: []frame.ExportDeclaration{{Name: "value", Contract: contract.Ref()}}}})
			root := source("provider", provider, "main", "value", contract.Ref())
			for _, id := range test.consumers {
				consumer := installNative(t, host, id, frame.Unit{
					Declaration: frame.UnitDeclaration{ID: "main", Profile: frame.NativeGo, Imports: []frame.ImportDeclaration{{Slot: "value", Contract: contract.Ref(), Fixed: []frame.ExportRef{root}}}, Exports: []frame.ExportDeclaration{{Name: "value", Contract: contract.Ref()}}},
					Setup: func(_ context.Context, setup frame.Setup) ([]frame.ExportValue, error) {
						text, err := frame.Required("value", contract).Get(setup)
						return []frame.ExportValue{frame.Export("value", contract).Value(text)}, err
					},
				})
				root = source(id, consumer, "main", "value", contract.Ref())
			}
			_, err = activate(ctx, host, framehost.PlanRequest{Realm: "original-realm", Roots: []frame.ExportRef{root}})
			testcheck.NoError(t, err)
			snapshot, err := host.Snapshot(ctx, realm, contract.Ref())
			testcheck.NoError(t, err)
			candidates, err := snapshot.Candidates(contract.Ref())
			testcheck.NoError(t, err)
			var original framehost.CandidateRef
			for _, candidate := range candidates {
				if candidate.Source() == root {
					original = candidate
				}
			}
			selection, err := framehost.SelectRefs(snapshot, contract.Ref(), "original", original)
			testcheck.NoError(t, err)
			plan, err := framehost.Capture(snapshot, selection)
			testcheck.NoError(t, err)
			owner, scope := ownerAndScope(t, host)
			config := framehost.UseConfig{Owner: owner, Scope: scope}
			use, err := host.Acquire(ctx, plan, config)
			testcheck.ErrorIs(t, err, nil, "live portable binding lost its original instance")
			defer use.Close(context.Background())
			expected := ""
			if realmBound {
				expected = "original-realm"
			}
			testcheck.NoError(t, framehost.BorrowExport(ctx, use, root, func(_ context.Context, actual string) error {
				if actual != expected {
					t.Errorf("portable borrow retargeted the captured instance: got=%q want=%q", actual, expected)
				}
				return nil
			}))
			accepted, err = plan.Snapshot()
			foreign := realmBound && realm != "original-realm"
			if foreign {
				if !errors.Is(err, frame.ErrInvalid) {
					t.Fatalf("cross-realm instances became reconstructible routing evidence: binding=%+v error=%v", accepted, err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if outcome, err := use.Close(ctx); err != nil || !outcome.Released {
				t.Fatalf("original Use did not release its holds: outcome=%+v error=%v", outcome, err)
			}
			for _, id := range append([]string{"provider"}, test.consumers...) {
				testcheck.NoError(t, host.Retire(ctx, frame.InstallationID(id)))
			}
			for _, id := range append([]string{"provider"}, test.consumers...) {
				testcheck.NoError(t, host.WaitRetired(ctx, frame.InstallationID(id)))
			}
			if foreign {
				_, err := plan.Snapshot()
				testcheck.ErrorIs(t, err, frame.ErrInvalid, "release proof erased original Realm provenance")
				return
			}
			restored, err := host.AcquireRecord(ctx, realm, "original-record", config)
			testcheck.ErrorIs(t, err, nil, "reconstructible binding could not restore")
			defer restored.Close(context.Background())
			if err := framehost.BorrowExport(ctx, restored, root, func(_ context.Context, actual string) error {
				if actual != expected {
					t.Errorf("restored binding selected another execution: got=%q want=%q", actual, expected)
				}
				return nil
			}); err != nil || driver.preparations.Load() != 2 {
				t.Fatalf("restoration changed binding or preparation ownership: preparations=%d error=%v", driver.preparations.Load(), err)
			}
			if use, err := host.Acquire(ctx, plan, config); use.Valid() || !errors.Is(err, framehost.ErrStaleBinding) {
				t.Fatalf("original captured roots adopted successor instances: valid=%t error=%v", use.Valid(), err)
			}
		})
	}
}

type selectionHandles struct {
	host       framehost.Host
	point      frame.Point[string, string]
	snapshot   framehost.Snapshot
	selections []framehost.Selection[string, string]
	plans      []framehost.BindingPlan
	sources    []frame.ExportRef
}

func newSelectionHandles(t *testing.T) selectionHandles {
	t.Helper()
	ctx := testContext(t)
	host := testHost(t, framehost.Config{})
	point, err := frame.NewPoint[string, string]("selection.handles", "1")
	testcheck.NoError(t, err)
	testcheck.NoError(t, host.Register(point))
	plugin := installNative(t, host, "providers", frame.Unit{
		Declaration: frame.UnitDeclaration{ID: "main", Profile: frame.NativeGo, Exports: []frame.ExportDeclaration{{Name: "first", Contract: point.Ref()}, {Name: "second", Contract: point.Ref()}}},
		Setup: func(context.Context, frame.Setup) ([]frame.ExportValue, error) {
			return []frame.ExportValue{frame.Offer("first", point).Value("first", "first"), frame.Offer("second", point).Value("second", "second")}, nil
		},
	})
	_, err = activate(ctx, host, unitRoot(frame.UnitRef{InstallationID: "providers", Release: plugin.Revision(), UnitID: "main"}))
	testcheck.NoError(t, err)
	snapshot, err := host.Snapshot(ctx, "", point.Ref())
	testcheck.NoError(t, err)
	candidates, err := framehost.Candidates(snapshot, point)
	if err != nil || len(candidates) != 2 {
		t.Fatalf("candidates: %d, %v", len(candidates), err)
	}
	fixture := selectionHandles{host: host, point: point, snapshot: snapshot}
	for _, candidate := range candidates {
		selected, err := framehost.Select(snapshot, point, "original", candidate)
		testcheck.NoError(t, err)
		plan, err := framehost.Capture(snapshot, selected.Ref())
		testcheck.NoError(t, err)
		fixture.selections = append(fixture.selections, selected)
		fixture.plans = append(fixture.plans, plan)
		fixture.sources = append(fixture.sources, candidate.Source())
	}
	return fixture
}

type admissionWaitContext struct {
	context.Context
	waiting chan struct{}
	once    sync.Once
}

func (c *admissionWaitContext) Done() <-chan struct{} {
	c.once.Do(func() { close(c.waiting) })
	return c.Context.Done()
}

func TestAcquireKeepsItsOriginalPlanAcrossAdmissionWait(t *testing.T) {
	fixture := newSelectionHandles(t)
	ctx := testContext(t)
	owner, scope := ownerAndScope(t, fixture.host)
	held, release := make(chan struct{}), make(chan struct{})
	var resume sync.Once
	t.Cleanup(func() { resume.Do(func() { close(release) }) })
	gate := make(chan error, 1)
	go func() {
		gate <- fixture.host.Admission().Admit(ctx, func(context.Context) error {
			close(held)
			<-release
			return nil
		})
	}()
	select {
	case <-held:
	case err := <-gate:
		t.Fatalf("admission did not enter its original operation: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	wait := &admissionWaitContext{Context: ctx, waiting: make(chan struct{})}
	type acquired struct {
		use framehost.Use
		err error
	}
	completed := make(chan acquired, 1)
	plan := fixture.plans[0]
	go func() {
		use, err := fixture.host.Acquire(wait, plan, framehost.UseConfig{Owner: owner, Scope: scope})
		completed <- acquired{use, err}
	}()
	select {
	case <-wait.waiting:
	case result := <-completed:
		t.Fatalf("acquisition did not wait for admission: %v", result.err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	plan = fixture.plans[1]
	resume.Do(func() { close(release) })
	testcheck.NoError(t, <-gate)
	var result acquired
	select {
	case result = <-completed:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if result.err != nil {
		t.Fatal(result.err)
	}
	t.Cleanup(func() { _, _ = result.use.Close(context.Background()) })
	if roots := result.use.Binding().Roots; len(roots) != 1 || roots[0] != fixture.sources[0] {
		t.Fatalf("original binding changed: %v", roots)
	}
	testcheck.ErrorIs(t, framehost.BorrowExport(ctx, result.use, fixture.sources[0], func(context.Context, string) error { return nil }), nil, "original binding did not retain its selected implementation")
	called := false
	err := framehost.BorrowExport(ctx, result.use, fixture.sources[1], func(context.Context, string) error { called = true; return nil })
	if called || !errors.Is(err, frame.ErrContractMismatch) {
		t.Errorf("replacement plan introduced another implementation: called=%t, %v", called, err)
	}
}

func TestOnePlanKeepsItsSelectionAcrossIndependentUses(t *testing.T) {
	fixture := newSelectionHandles(t)
	ctx := testContext(t)
	owner, scope := ownerAndScope(t, fixture.host)
	plan := fixture.plans[0]
	first, err := fixture.host.Acquire(ctx, plan, framehost.UseConfig{Owner: owner, Scope: scope})
	testcheck.NoError(t, err)
	defer first.Close(ctx)
	testcheck.NoError(t, fixture.host.With(ctx, scope, plan, func(access framehost.Access) error {
		if _, err := first.Close(ctx); err != nil {
			return err
		}
		members, err := fixture.selections[0].Members(access)
		if err != nil {
			return err
		}
		if len(members) != 1 || members[0].Source != fixture.sources[0] {
			t.Errorf("another Use's exit changed the captured selection: %+v", members)
		}
		return nil
	}))
}

func TestReplacingSnapshotCannotRewriteExistingSelection(t *testing.T) {
	fixture := newSelectionHandles(t)
	original := fixture.snapshot
	fresh, err := fixture.host.Snapshot(t.Context(), "", fixture.point.Ref())
	testcheck.NoError(t, err)
	fixture.snapshot = fresh
	_, err = framehost.Capture(fixture.snapshot, fixture.selections[0].Ref())
	testcheck.ErrorIs(t, err, frame.ErrInvalid, "another catalog read rewrote selection provenance")
	_, err = framehost.Capture(original, fixture.selections[0].Ref())
	testcheck.ErrorIs(t, err, nil, "replacing a handle invalidated the original selection")
}

func TestUnissuedSelectionHandlesCannotAdmitWork(t *testing.T) {
	fixture := newSelectionHandles(t)
	ctx := testContext(t)
	var snapshot framehost.Snapshot
	_, err := snapshot.Candidates(fixture.point.Ref())
	testcheck.ErrorIs(t, err, frame.ErrInvalid, "unissued snapshot returned candidates")
	_, err = snapshot.Revision(fixture.point.Ref())
	testcheck.ErrorIs(t, err, frame.ErrInvalid, "unissued snapshot returned a catalog revision")
	_, err = framehost.Capture(snapshot)
	testcheck.ErrorIs(t, err, frame.ErrInvalid, "unissued snapshot produced a plan")
	_, err = framehost.SelectOne(fixture.snapshot, fixture.point, "missing", nil)
	testcheck.ErrorIs(t, err, frame.ErrInvalid, "selected one without a chooser")
	_, err = framehost.SelectMany(fixture.snapshot, fixture.point, "missing", nil)
	testcheck.ErrorIs(t, err, frame.ErrInvalid, "selected many without a chooser")
	var plan framehost.BindingPlan
	_, err = plan.Snapshot()
	testcheck.ErrorIs(t, err, frame.ErrInvalid, "unissued plan produced a binding")
	owner, scope := ownerAndScope(t, fixture.host)
	_, err = fixture.host.Acquire(ctx, plan, framehost.UseConfig{Owner: owner, Scope: scope})
	testcheck.ErrorIs(t, err, frame.ErrInvalid, "unissued plan admitted a use")
	_, err = fixture.host.Activate(ctx, plan)
	testcheck.ErrorIs(t, err, frame.ErrInvalid, "unissued plan admitted activation")
}
