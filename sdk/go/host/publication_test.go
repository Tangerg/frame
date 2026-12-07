package host_test

import (
	"context"
	"errors"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"weak"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	"github.com/Tangerg/frame/sdk/go/value"
)

func TestPublicationPreparationCancelsItsAdmissionWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		host := testHost(t, framehost.Config{})
		point := metadataTestPoint[string](t, host)
		var instance string
		plugin := installNative(t, host, "provider", framehost.Unit{
			Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo, Exports: []framehost.ExportDeclaration{{Name: "member", Contract: point.Ref()}}},
			Setup: func(_ context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
				instance = setup.InstanceID()
				return []framehost.ExportValue{framehost.Offer("member", point).Value("original", "value")}, nil
			},
		})
		_, err := host.Activate(t.Context(), source("provider", plugin, "main", "member", point.Ref()))
		testcheck.NoError(t, err)
		entered, resume, left := make(chan struct{}), make(chan struct{}), make(chan error, 1)
		go func() {
			left <- host.Admission().Admit(t.Context(), func(context.Context) error {
				close(entered)
				<-resume
				return nil
			})
		}()
		<-entered
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		prepared := make(chan error, 1)
		go func() {
			_, err := host.PreparePublication(ctx, instance, framehost.Offer("dynamic", point).Value("next", "value"))
			prepared <- err
		}()
		synctest.Wait()
		cancel()
		synctest.Wait()
		select {
		case err := <-prepared:
			testcheck.ErrorIs(t, err, context.Canceled, "publication preparation lost caller cancellation")
		default:
			t.Error("publication preparation waited on instance lifetime after caller cancellation")
		}
		close(resume)
		testcheck.NoError(t, <-left)
	})
}

func TestDynamicPublicationCannotReplaceDeclaredSetup(t *testing.T) {
	for _, scenario := range []struct {
		name  string
		depth int
	}{{"direct", 1}, {"transitive", 2}} {
		t.Run(scenario.name, func(t *testing.T) {
			depth := scenario.depth
			ctx := testContext(t)
			var retained value.JSON
			business := framehost.UseOwner{ID: "consumer.documents", Held: func(_ context.Context, id framehost.InstallationID) ([]value.Digest, error) {
				if retained == (value.JSON{}) {
					return nil, nil
				}
				binding, err := framehost.ParseBinding(retained.Bytes())
				if err != nil {
					return nil, err
				}
				var releases []value.Digest
				for _, dependency := range binding.Dependencies() {
					if dependency.InstallationID == id {
						releases = append(releases, dependency.Release)
					}
				}
				return releases, nil
			}}
			host := testHost(t, framehost.Config{UseOwners: []framehost.UseOwner{business}})
			point, _ := framehost.NewPoint[string, string]("example.binding.inputs", "1")
			service, _ := framehost.NewContract[string]("example.binding.output", "1")
			testcheck.NoError(t, host.Register(point, service))
			var providerID string
			provider := installNative(t, host, "provider", framehost.Unit{
				Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo, Exports: []framehost.ExportDeclaration{{Name: "input", Contract: point.Ref()}}},
				Setup: func(_ context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
					providerID = setup.InstanceID()
					return []framehost.ExportValue{framehost.Offer("input", point).Value("original", "original-value")}, nil
				},
			})
			providerSource := source("provider", provider, "main", "input", point.Ref())
			_, err := host.Activate(ctx, providerSource)
			testcheck.NoError(t, err)
			var setups atomic.Int64
			plugins := []*framehost.Plugin{provider}
			root := providerSource
			for _, id := range []string{"consumer", "downstream"}[:depth] {
				dependency := root
				consumer := installNative(t, host, id, framehost.Unit{
					Declaration: framehost.UnitDeclaration{
						ID: "main", Profile: framehost.NativeGo,
						Imports: []framehost.ImportDeclaration{{Slot: "input", Contract: dependency.Contract, Fixed: []framehost.ExportRef{dependency}}}, Exports: []framehost.ExportDeclaration{{Name: "output", Contract: service.Ref()}},
					},
					Setup: func(_ context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
						setups.Add(1)
						inputs, err := setup.Imports("input")
						if err != nil {
							return nil, err
						}
						return []framehost.ExportValue{framehost.Export("output", service).Value(inputs[0].Value.(string))}, nil
					},
				})
				plugins = append(plugins, consumer)
				root = source(id, consumer, "main", "output", service.Ref())
			}
			plan, err := host.Plan(ctx, root)
			testcheck.NoError(t, err)
			owner, grant := ownerAndScope(t, host)
			testcheck.NoError(t, host.Admission().Admit(ctx, func(admitted context.Context) error {
				if err := host.Admission().ValidateScope(grant); err != nil {
					return err
				}
				binding, err := host.ValidatePlanUnder(admitted, plan)
				if err != nil {
					return err
				}
				retained, err = binding.Canonical()
				return err
			}))
			snapshot, err := host.Snapshot(ctx, point.Ref())
			testcheck.NoError(t, err)
			candidates, err := framehost.Candidates(snapshot, point)
			if err != nil || len(candidates) != 1 {
				t.Fatalf("original candidate: %v, %v", candidates, err)
			}
			testcheck.NoError(t, host.Withdraw(ctx, candidates[0].ID()))
			_, err = host.Publish(ctx, "replacement", preparePublication(t, host, providerID, framehost.Offer("input", point).Value("dynamic", "dynamic-value")))
			testcheck.NoError(t, err)
			err = host.Admission().Admit(ctx, func(admitted context.Context) error {
				_, err := host.ValidatePlanUnder(admitted, plan)
				return err
			})
			testcheck.ErrorIs(t, err, framehost.ErrUnavailable, "dynamic replacement entered durable admission")
			use, err := host.Acquire(ctx, plan, framehost.UseConfig{Owner: owner, Scope: grant})
			if !errors.Is(err, framehost.ErrUnavailable) || use.Valid() || setups.Load() != 0 {
				t.Fatalf("dynamic replacement reached setup: use=%v, err=%v, setups=%d", use, err, setups.Load())
			}
			var records []framehost.InstallationRecord
			for _, id := range []framehost.InstallationID{"provider", "consumer", "downstream"}[:depth+1] {
				record, _ := host.Installation(id)
				records = append(records, record)
			}
			_, err = owner.Close(ctx)
			testcheck.NoError(t, err)
			_, err = host.Close(ctx)
			testcheck.NoError(t, err)
			admission := framehost.NewAdmission()
			restored := testHost(t, framehost.Config{
				Authority: durableDouble{InstallationStore: newRestorationStore(records...), ExecutionProtection: acceptedProtection{}, admission: admission},
				UseOwners: []framehost.UseOwner{business},
				ReadAcceptedBinding: func(admitted context.Context, id string, scope framehost.ScopeGrant) (framehost.BindingSnapshot, error) {
					if err := admission.CheckAdmitted(admitted); err != nil {
						return framehost.BindingSnapshot{}, err
					}
					if id != "original-record" || scope.ID() != grant.ID() {
						return framehost.BindingSnapshot{}, framehost.ErrUnavailable
					}
					return framehost.ParseBinding(retained.Bytes())
				},
			})
			testcheck.NoError(t, restored.Register(point, service))
			testcheck.NoError(t, restored.Restore(ctx, plugins))
			newOwner, newScope := ownerAndScope(t, restored)
			recovered, err := restored.AcquireRecord(ctx, "", "original-record", framehost.UseConfig{Owner: newOwner, Scope: newScope})
			testcheck.NoError(t, err)
			testcheck.NoError(t, framehost.BorrowExport(ctx, recovered, root, func(_ context.Context, value string) error {
				if value != "original-value" {
					t.Fatalf("reconstructed setup used %q", value)
				}
				return nil
			}))
			binding, err := framehost.ParseBinding(retained.Bytes())
			testcheck.NoError(t, err)
			originalID, _ := binding.Identity()
			restoredID, _ := recovered.Binding().Identity()
			if originalID != restoredID || setups.Load() != int64(depth) {
				t.Fatalf("reconstruction changed the original graph: identity=%v, setups=%d", originalID == restoredID, setups.Load())
			}
		})
	}
}

func TestSetupRechecksOriginalExportAfterSlowPreparation(t *testing.T) {
	ctx := testContext(t)
	host := testHost(t, framehost.Config{})
	point, _ := framehost.NewPoint[string, string]("example.slow.inputs", "1")
	service, _ := framehost.NewContract[string]("example.slow.output", "1")
	testcheck.NoError(t, host.Register(point, service))
	var providerID string
	provider := installNative(t, host, "provider", framehost.Unit{
		Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo, Exports: []framehost.ExportDeclaration{{Name: "input", Contract: point.Ref()}}},
		Setup: func(_ context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
			providerID = setup.InstanceID()
			return []framehost.ExportValue{framehost.Offer("input", point).Value("original", "original-value")}, nil
		},
	})
	dependency := source("provider", provider, "main", "input", point.Ref())
	entered, resume := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(resume) })
	defer unblock()
	consumer := installNative(t, host, "consumer", framehost.Unit{
		Declaration: framehost.UnitDeclaration{
			ID: "main", Profile: framehost.NativeGo,
			Imports: []framehost.ImportDeclaration{{Slot: "input", Contract: point.Ref(), Fixed: []framehost.ExportRef{dependency}}}, Exports: []framehost.ExportDeclaration{{Name: "output", Contract: service.Ref()}},
		},
		Setup: func(ctx context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
			inputs, err := setup.Imports("input")
			if err != nil {
				return nil, err
			}
			close(entered)
			select {
			case <-resume:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			return []framehost.ExportValue{framehost.Export("output", service).Value(inputs[0].Value.(string))}, nil
		},
	})
	root := source("consumer", consumer, "main", "output", service.Ref())
	finished := make(chan error, 1)
	go func() { _, err := host.Activate(ctx, root); finished <- err }()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	snapshot, err := host.Snapshot(ctx, point.Ref())
	testcheck.NoError(t, err)
	candidates, err := framehost.Candidates(snapshot, point)
	if err != nil || len(candidates) != 1 {
		t.Fatalf("original candidate: %v, %v", candidates, err)
	}
	testcheck.NoError(t, host.Withdraw(ctx, candidates[0].ID()))
	_, err = host.Publish(ctx, "replacement", preparePublication(t, host, providerID, framehost.Offer("input", point).Value("dynamic", "dynamic-value")))
	testcheck.NoError(t, err)
	unblock()
	testcheck.ErrorIs(t, <-finished, framehost.ErrUnavailable, "slow setup outlived its original export admission")
}

func TestSetupDeclarationOwnsExportReconstruction(t *testing.T) {
	host := testHost(t, framehost.Config{})
	service, err := framehost.NewContract[string]("example.reconstruction.service", "1")
	testcheck.NoError(t, err)
	point, err := framehost.NewPoint[string, string]("example.reconstruction.point", "1")
	testcheck.NoError(t, err)
	testcheck.NoError(t, host.Register(service, point))
	plugin := installNative(t, host, "provider", framehost.Unit{
		Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo, Exports: []framehost.ExportDeclaration{{Name: "service", Contract: service.Ref()}, {Name: "declared", Contract: point.Ref()}}},
		Setup: func(context.Context, framehost.Setup) ([]framehost.ExportValue, error) {
			return []framehost.ExportValue{
				{Name: "service", Contract: service.Ref(), Value: "service value"},
				{Name: "declared", Contract: point.Ref(), Metadata: "declared metadata", Value: "declared value"},
				{Name: "dynamic", Contract: point.Ref(), Metadata: "dynamic metadata", Value: "dynamic value"},
			}, nil
		},
	})
	_, err = host.ActivateUnit(t.Context(), "", framehost.UnitRef{InstallationID: "provider", Release: plugin.Revision(), UnitID: "main"})
	testcheck.NoError(t, err)
	owner, scope := ownerAndScope(t, host)
	config := framehost.UseConfig{Owner: owner, Scope: scope}
	for _, test := range []struct {
		name     string
		contract framehost.ContractRef
		declared bool
	}{
		{name: "service", contract: service.Ref(), declared: true},
		{name: "declared", contract: point.Ref(), declared: true},
		{name: "dynamic", contract: point.Ref()},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := source("provider", plugin, "main", test.name, test.contract)
			if test.declared {
				plan, err := host.Plan(t.Context(), root)
				testcheck.NoError(t, err)
				if _, err := plan.Snapshot(); err != nil {
					t.Fatalf("declared plan cannot reconstruct its slot: %v", err)
				}
				use, err := host.Acquire(t.Context(), plan, config)
				if err != nil {
					t.Fatalf("exact acquisition lost the declared slot: %v", err)
				}
				_, err = use.Close(t.Context())
				testcheck.NoError(t, err)
			}
			snapshot, err := host.Snapshot(t.Context(), test.contract)
			testcheck.NoError(t, err)
			candidates, err := snapshot.Candidates(test.contract)
			testcheck.NoError(t, err)
			var selected []framehost.CandidateRef
			for _, candidate := range candidates {
				if candidate.Source() == root {
					selected = append(selected, candidate)
				}
			}
			if len(selected) != 1 {
				t.Fatalf("expected one original publication, got %d", len(selected))
			}
			selection, err := framehost.SelectRefs(snapshot, test.contract, "original", selected...)
			testcheck.NoError(t, err)
			captured, err := framehost.Capture(snapshot, selection)
			testcheck.NoError(t, err)
			_, err = captured.Snapshot()
			if test.declared && err != nil || !test.declared && !errors.Is(err, frame.ErrInvalid) {
				t.Fatalf("captured reconstruction disagrees with declaration=%t: %v", test.declared, err)
			}
			use, err := host.Acquire(t.Context(), captured, config)
			if err != nil {
				t.Fatalf("captured acquisition: %v", err)
			}
			testcheck.NoError(t, framehost.BorrowExport(t.Context(), use, root, func(_ context.Context, value string) error {
				if value != test.name+" value" {
					t.Errorf("borrowed another publication: %q", value)
				}
				return nil
			}))
			_, err = use.Close(t.Context())
			testcheck.NoError(t, err)
		})
	}
}

type blockedPublicationMetadata struct {
	value.JSON
	entered chan struct{}
	resume  chan struct{}
}

func (m blockedPublicationMetadata) MarshalJSON() ([]byte, error) {
	if m.entered != nil {
		close(m.entered)
		<-m.resume
	}
	return m.JSON.MarshalJSON()
}

func TestPublicationPreparationRetainsItsInstanceUntilCallbackReturns(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		host := testHost(t, framehost.Config{})
		point := metadataTestPoint[blockedPublicationMetadata](t, host)
		encoded, err := value.ParseJSON([]byte(`"metadata"`))
		testcheck.NoError(t, err)
		var instance string
		cleaned := make(chan struct{})
		plugin := installNative(t, host, "publisher", framehost.Unit{
			Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo, Exports: []framehost.ExportDeclaration{{Name: "member", Contract: point.Ref()}}},
			Setup: func(_ context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
				instance = setup.InstanceID()
				if _, err := setup.Cleanup("original provider", func() error { close(cleaned); return nil }); err != nil {
					return nil, err
				}
				return []framehost.ExportValue{framehost.Offer("member", point).Value(blockedPublicationMetadata{JSON: encoded}, "value")}, nil
			},
		})
		_, err = host.Activate(t.Context(), source("publisher", plugin, "main", "member", point.Ref()))
		testcheck.NoError(t, err)
		entered, resume := make(chan struct{}), make(chan struct{})
		finished := make(chan error, 1)
		go func() {
			request, err := host.PreparePublication(t.Context(), instance, framehost.Offer("dynamic", point).Value(blockedPublicationMetadata{JSON: encoded, entered: entered, resume: resume}, "value"))
			if request.Valid() {
				t.Error("retired instance produced publication authority")
			}
			finished <- err
		}()
		<-entered
		testcheck.NoError(t, host.Retire(t.Context(), "publisher"))
		synctest.Wait()
		select {
		case <-cleaned:
			t.Error("provider cleaned while its metadata callback was still running")
		default:
		}
		close(resume)
		if err := <-finished; err == nil {
			t.Fatal("publication preparation accepted a retired instance")
		}
		testcheck.NoError(t, host.WaitInstanceRetired(t.Context(), instance))
		select {
		case <-cleaned:
		default:
			t.Fatal("provider did not clean after its original callback returned")
		}
	})
}

func TestWithdrawnPayloadsLiveOnlyThroughTheirAcceptedUse(t *testing.T) {
	ctx := testContext(t)
	host := testHost(t, framehost.Config{})
	point, err := framehost.NewPoint[string, *retainedPayload]("test.retention", "1")
	testcheck.NoError(t, err)
	testcheck.NoError(t, host.Register(point))
	refs := make(map[string]weak.Pointer[retainedPayload])
	offer := func(name string) framehost.ExportValue {
		payload := new(retainedPayload)
		refs[name] = weak.Make(payload)
		return framehost.Offer(name, point).Value(name, payload)
	}
	plugin := installNative(t, host, "publisher", framehost.Unit{
		Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo, Exports: []framehost.ExportDeclaration{{Name: "initial", Contract: point.Ref()}}},
		Setup: func(context.Context, framehost.Setup) ([]framehost.ExportValue, error) {
			return []framehost.ExportValue{offer("initial")}, nil
		},
	})
	owner, scope := ownerAndScope(t, host)
	running, err := host.StartUnit(ctx, scope, framehost.UnitRef{InstallationID: "publisher", Release: plugin.Revision(), UnitID: "main"})
	testcheck.NoError(t, err)
	t.Cleanup(func() { testcheck.Check(t, running.Stop(testContext(t))) })
	_, err = host.Publish(ctx, "publish", preparePublication(t, host, running.ID(), offer("dynamic")))
	testcheck.NoError(t, err)
	snapshot, err := host.Snapshot(ctx, point.Ref())
	testcheck.NoError(t, err)
	candidates, err := framehost.Candidates(snapshot, point)
	if err != nil || len(candidates) != 2 {
		t.Fatalf("original candidates: %v, %v", candidates, err)
	}
	selection, err := framehost.Select(snapshot, point, "all", candidates...)
	testcheck.NoError(t, err)
	plan, err := framehost.Capture(snapshot, selection.Ref())
	testcheck.NoError(t, err)
	use, err := host.Acquire(ctx, plan, framehost.UseConfig{Owner: owner, Scope: scope})
	testcheck.NoError(t, err)
	for _, candidate := range candidates {
		testcheck.NoError(t, host.Withdraw(ctx, candidate.ID()))
	}
	runtime.GC()
	testcheck.NoError(t, framehost.Borrow(ctx, use, selection, func(_ context.Context, values []*retainedPayload) error {
		for index, value := range values {
			if value == nil || value != refs[candidates[index].Metadata].Value() {
				t.Fatal("withdrawal replaced a borrowed object")
			}
		}
		return nil
	}))
	if result, err := use.Close(ctx); err != nil || !result.Released {
		t.Fatalf("original Use: %+v, %v", result, err)
	}
	for name, ref := range refs {
		t.Run(name, func(t *testing.T) { awaitCollected(t, ref) })
	}
	runtime.KeepAlive(host)
}

type publicationMetadata func()

func (m publicationMetadata) MarshalJSON() ([]byte, error) {
	m()
	return []byte(`"metadata"`), nil
}

func scopedPublisher(t *testing.T) (framehost.Host, framehost.ScopeGrant, framehost.RunningUnit, framehost.Point[string, string]) {
	t.Helper()
	host := testHost(t, framehost.Config{})
	descriptor := []byte(`{"protocol":"publication-test"}`)
	value, err := framehost.NewDescriptorContract[string]("publication.value", "1", descriptor)
	testcheck.NoError(t, err)
	point, err := framehost.NewPortablePoint[string]("publication.point", "1", []byte(`{"type":"string"}`), value)
	testcheck.NoError(t, err)
	testcheck.NoError(t, host.Register(point, value))
	release := make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	t.Cleanup(unblock)
	plugin := installNative(t, host, "publisher", framehost.Unit{
		Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo, Exports: []framehost.ExportDeclaration{{Name: "initial", Contract: point.Ref()}}},
		Setup: func(_ context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
			_, err := setup.Cleanup("publication-owner", func() error { <-release; return nil })
			if err != nil {
				return nil, err
			}
			return []framehost.ExportValue{framehost.Offer("initial", point).Value("initial", "value")}, nil
		},
	})
	grant, err := host.Admission().OpenScope(t.Context(), "publisher-scope")
	testcheck.NoError(t, err)
	running, err := host.StartUnit(t.Context(), grant, framehost.UnitRef{InstallationID: "publisher", Release: plugin.Revision(), UnitID: "main"})
	testcheck.NoError(t, err)
	t.Cleanup(func() {
		unblock()
		testcheck.Check(t, running.Stop(testContext(t)))
	})
	return host, grant, running, point
}

func TestPublicationRejectsFencedGrantBeforeMetadataPreparation(t *testing.T) {
	host, grant, running, point := scopedPublisher(t)
	host.Admission().FenceScope(grant.ID())
	testcheck.ErrorIs(t, host.Admission().ValidateScope(grant), framehost.ErrFenced, "original grant remained valid")
	prepared := false
	_, err := host.PreparePublication(t.Context(), running.ID(), framehost.ExportValue{
		Name: "late", Contract: point.Ref(), Value: "value", Metadata: publicationMetadata(func() { prepared = true }),
	})
	if err == nil || prepared {
		t.Fatalf("revoked publisher reached metadata preparation: prepared=%v error=%v", prepared, err)
	}
	_, err = host.Publication(running.ID(), "revoked-publication")
	testcheck.ErrorIs(t, err, framehost.ErrUnavailable, "revoked publisher retained a publication")
}

func TestPublicationRechecksOriginalGrantAfterMetadataPreparation(t *testing.T) {
	previous := runtime.GOMAXPROCS(1)
	defer runtime.GOMAXPROCS(previous)
	host, grant, running, point := scopedPublisher(t)
	prepared := false
	request, err := host.PreparePublication(t.Context(), running.ID(), framehost.ExportValue{
		Name: "late", Contract: point.Ref(), Value: "value", Metadata: publicationMetadata(func() {
			prepared = true
			host.Admission().FenceScope(grant.ID())
		}),
	})
	if err == nil || !prepared || request.Valid() {
		t.Fatalf("revoked preparation produced publication authority: prepared=%v request=%v error=%v", prepared, request, err)
	}
	_, err = host.Publication(running.ID(), "revoked-during-preparation")
	testcheck.ErrorIs(t, err, framehost.ErrUnavailable, "late publication entered the catalog")
}

func preparePublication(t *testing.T, host framehost.Host, instanceID string, value framehost.ExportValue) framehost.PublicationRequest {
	t.Helper()
	request, err := host.PreparePublication(t.Context(), instanceID, value)
	testcheck.NoError(t, err)
	return request
}

func TestPublicationReplayRetainsItsOriginalIdentity(t *testing.T) {
	host, _, running, point := scopedPublisher(t)
	value := framehost.Offer("dynamic", point).Value("metadata", "value")
	request := preparePublication(t, host, running.ID(), value)
	first, err := host.Publish(t.Context(), "original", request)
	testcheck.NoError(t, err)
	copied := request
	if replayed, err := host.Publish(t.Context(), "original", copied); err != nil || replayed != first {
		t.Fatalf("copied request replaced its original prepared value: %+v, %v", replayed, err)
	}
	value.Value = "mutated after preparation"
	value.Metadata = "mutated after preparation"
	replayed, err := host.Publish(t.Context(), "original", request)
	if err != nil || replayed != first {
		t.Fatalf("replay replaced its original publication: first=%+v replay=%+v error=%v", first, replayed, err)
	}
	for _, replacement := range []framehost.ExportValue{
		framehost.Offer("dynamic", point).Value("different", "value"),
		framehost.Offer("dynamic", point).Value("metadata", "another implementation"),
		framehost.Offer("dynamic", point).Value("metadata", "value"),
	} {
		other := preparePublication(t, host, running.ID(), replacement)
		_, err := host.Publish(t.Context(), "original", other)
		testcheck.ErrorIs(t, err, framehost.ErrStaleBinding, "publication identity accepted a different request")
	}
	testcheck.NoError(t, host.Withdraw(t.Context(), first.ID))
	_, err = host.Publish(t.Context(), "original", request)
	testcheck.ErrorIs(t, err, framehost.ErrStaleBinding, "withdrawn original was republished by replay")
	next, err := host.Publish(t.Context(), "new-membership", request)
	if err != nil || next.ID == first.ID {
		t.Fatalf("new operation reused a withdrawn membership: %+v, %v", next, err)
	}
}

func TestPublicationRequestCannotCrossHosts(t *testing.T) {
	host, _, running, point := scopedPublisher(t)
	request := preparePublication(t, host, running.ID(), framehost.Offer("dynamic", point).Value("metadata", "value"))
	other := testHost(t, framehost.Config{})
	_, err := other.Publish(t.Context(), "foreign", request)
	testcheck.ErrorIs(t, err, frame.ErrInvalid, "another host accepted publication authority")
}
