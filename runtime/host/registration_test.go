package host_test

import (
	"context"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"errors"
	"runtime"
	"sync/atomic"
	"testing"

	"github.com/Tangerg/frame/internal/testcheck"
	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/sdk/go"
	"github.com/Tangerg/frame/sdk/go/contractgen"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

func TestDriverRegistrationRequiresAnInstance(t *testing.T) {
	host := testHost(t, framehost.Config{})
	testcheck.ErrorIs(t, host.RegisterDriver(nil), frame.ErrInvalid, "registered absent driver")
	testcheck.ErrorIs(t, host.RegisterDriver((*realmValueDriver)(nil)), frame.ErrInvalid, "registered nil driver pointer")
	created, err := framehost.New(t.Context(), framehost.Config{Drivers: []framehost.Driver{nil}})
	if created.Valid() {
		_, _ = created.Close(t.Context())
	}
	if created.Valid() || !errors.Is(err, frame.ErrInvalid) {
		t.Errorf("constructed host with absent driver: valid=%t, err=%v", created.Valid(), err)
	}
}

func TestDeclarationRegistrationRejectsUnissuedHandleAtomically(t *testing.T) {
	host := testHost(t, framehost.Config{})
	service, err := frame.NewContract[string]("example.original", "1")
	testcheck.NoError(t, err)
	testcheck.ErrorIs(t, host.Register(service, frame.Contract[string]{}), frame.ErrInvalid, "registered unissued declaration")
	testcheck.ErrorIs(t, host.Register(service, (*frame.Contract[string])(nil)), frame.ErrInvalid, "registered nil declaration pointer")
	_, err = host.ValueContract(service.Ref())
	testcheck.ErrorIs(t, err, frame.ErrContractMismatch, "failed registration left the first contract in the registry")
}

func TestFailedHostConstructionDoesNotRegisterPartialBusinessOwners(t *testing.T) {
	admission := framehost.NewAdmission()
	owner := ownerHolding("consumer.original")
	if host, err := framehost.New(t.Context(), framehost.Config{Authority: admission, UseOwners: []framehost.UseOwner{owner, {ID: "consumer.incomplete"}}}); host.Valid() || !errors.Is(err, frame.ErrInvalid) {
		t.Fatalf("invalid construction was accepted: %v, %v", host, err)
	}
	testcheck.ErrorIs(t, admission.RegisterUseOwner(owner), nil, "failed constructor left another registered authority")
}

func TestActualExportsRejectNilValues(t *testing.T) {
	host := testHost(t, framehost.Config{})
	contract, err := frame.NewContract[any]("example.present", "1")
	testcheck.NoError(t, err)
	testcheck.NoError(t, host.Register(contract))
	plugin := installNative(t, host, "absent-value", frame.Unit{
		Declaration: frame.UnitDeclaration{ID: "main", Profile: frame.NativeGo, Exports: []frame.ExportDeclaration{{Name: "actual", Contract: contract.Ref()}}},
		Setup: func(context.Context, frame.Setup) ([]frame.ExportValue, error) {
			return []frame.ExportValue{frame.Export("actual", contract).Value(nil)}, nil
		},
	})
	_, err = activate(t.Context(), host, exportRoots(source("absent-value", plugin, "main", "actual", contract.Ref())))
	testcheck.ErrorIs(t, err, frame.ErrContractMismatch, "nil was published as an actual service")
}

func TestRegistrationRequiresExactIdentityAfterShapeCompatibleChanges(t *testing.T) {
	capability := func(method frame.MethodDescriptor) frame.Capability {
		t.Helper()
		contract, err := frame.AdmitCapability(frame.CapabilityDescriptor{Protocol: frame.CapabilityProtocol, Reference: "document.query", Methods: []frame.MethodDescriptor{method}})
		testcheck.NoError(t, err)
		return contract
	}
	method := frame.MethodDescriptor{
		Name:   "read",
		Kind:   frame.Query,
		Input:  jsontext.Value(`{"type":"string","enum":["text"]}`),
		Output: jsontext.Value(`{"type":"string","enum":["plain"]}`),
	}
	before := capability(method)
	method.Input = jsontext.Value(`{"type":"string","enum":["text","html"]}`)
	expanded := capability(method)
	diff, err := contractgen.Compare(before, expanded)
	if err != nil || diff.Compatibility != contractgen.ShapeCompatible || diff.Before == diff.After ||
		len(diff.Changes) != 1 || diff.Changes[0].Facet != "input" {
		t.Fatalf("input widening lost its shape or identity: %+v, %v", diff, err)
	}
	reverse, err := contractgen.Compare(expanded, before)
	if err != nil || reverse.Compatibility != contractgen.Breaking {
		t.Fatalf("input narrowing was not detected: %+v, %v", reverse, err)
	}
	method.Output = jsontext.Value(`{"type":"string","enum":["plain","styled"]}`)
	widened, err := contractgen.Compare(expanded, capability(method))
	if err != nil || widened.Compatibility != contractgen.Breaking || len(widened.Changes) != 1 || widened.Changes[0].Facet != "output" {
		t.Fatalf("new output values were treated as safe for the original caller: %+v, %v", widened, err)
	}

	h := testHost(t, framehost.Config{})
	initial, err := frame.NewPortableContract[frame.Service]("1", before)
	testcheck.NoError(t, err)
	testcheck.NoError(t, h.Register(initial))
	duplicate, err := frame.NewPortableContract[frame.Service]("1", expanded)
	testcheck.NoError(t, err)
	testcheck.ErrorIs(t, h.Register(duplicate), frame.ErrContractMismatch, "shape-compatible descriptor reused the original identity")
}

func TestPortableExportsRequireTheDeclaredServiceBinding(t *testing.T) {
	method, err := frame.NewMethod[string, string](frame.MethodConfig{Name: "read", Kind: frame.Query})
	testcheck.NoError(t, err)
	declared, err := frame.NewCapability("test.documents", method)
	testcheck.NoError(t, err)
	contract, err := frame.NewPortableContract[frame.Service]("1", declared)
	testcheck.NoError(t, err)
	point, err := frame.NewPortablePoint[struct{}]("test.members", "1", []byte("true"), contract)
	testcheck.NoError(t, err)
	other, err := frame.NewCapability("test.receipts", method)
	testcheck.NoError(t, err)
	wrong, err := frame.Implement(other, method.Handle(func(_ context.Context, invocation frame.Invocation) (framevalue.JSON, error) {
		return invocation.Input(), nil
	}))
	testcheck.NoError(t, err)
	for _, export := range []frame.ExportValue{
		frame.Export("empty", contract).Value(frame.Service{}),
		frame.Export("wrong", contract).Value(wrong),
		frame.Offer("contribution", point).Value(struct{}{}, wrong),
	} {
		t.Run(export.Name, func(t *testing.T) {
			host := testHost(t, framehost.Config{})
			testcheck.NoError(t, host.Register(contract, point))
			plugin := installNative(t, host, "provider", frame.Unit{
				Declaration: frame.UnitDeclaration{ID: "main", Profile: frame.NativeGo, Exports: []frame.ExportDeclaration{export.ExportDeclaration}},
				Setup: func(context.Context, frame.Setup) ([]frame.ExportValue, error) {
					return []frame.ExportValue{export}, nil
				},
			})
			_, err := activate(t.Context(), host, exportRoots(source("provider", plugin, "main", export.Name, export.Contract)))
			testcheck.ErrorIs(t, err, frame.ErrContractMismatch, "incorrect service published")
		})
	}
}

func TestContractBatchRejectsConflictsWithoutPartialRegistration(t *testing.T) {
	text, _ := frame.NewContract[string]("example.batch", "1")
	number, _ := frame.NewContract[int]("example.batch", "1")
	point, _ := frame.NewPoint[string, string]("example.batch", "1")
	pointMetadata, _ := frame.NewPoint[int, string]("example.batch", "1")
	pointValue, _ := frame.NewPoint[string, int]("example.batch", "1")
	event, _ := frame.NewEvent[string]("example.batch", "1")
	eventPayload, _ := frame.NewEvent[int]("example.batch", "1")
	portable := func(descriptor string) frame.Contract[string] {
		value, err := frame.NewDescriptorContract[string]("example.batch", "1", []byte(descriptor))
		testcheck.NoError(t, err)
		return value
	}
	for _, test := range []struct {
		name   string
		first  frame.Declaration
		second frame.Declaration
	}{
		{name: "native service type", first: text, second: number},
		{name: "point metadata type", first: point, second: pointMetadata},
		{name: "point value type", first: point, second: pointValue},
		{name: "event payload type", first: event, second: eventPayload},
		{name: "portable descriptor", first: portable(`{"method":"one"}`), second: portable(`{"method":"two"}`)},
		{name: "execution mode", first: text, second: portable(`{"method":"portable"}`)},
	} {
		t.Run(test.name, func(t *testing.T) {
			host := testHost(t, framehost.Config{})
			unrelated, _ := frame.NewContract[string]("example.unrelated", "1")
			testcheck.ErrorIs(t, host.Register(unrelated, test.first, test.second), frame.ErrContractMismatch, "conflicting batch was admitted")
			_, err := host.ValueContract(unrelated.Ref())
			testcheck.ErrorIs(t, err, frame.ErrContractMismatch, "failed batch partially registered a declaration")
			testcheck.ErrorIs(t, host.Register(test.second, test.second), nil, "failed batch retained its first declaration")
			if test.first.Ref() != test.second.Ref() {
				_, err := host.ValueContract(test.first.Ref())
				testcheck.ErrorIs(t, err, frame.ErrContractMismatch, "nominal key admitted an unregistered reference")
			}
			testcheck.ErrorIs(t, host.Register(test.first), frame.ErrContractMismatch, "sequential registration differs from batch admission")
		})
	}
}

func TestContractKindsKeepIndependentNominalIdentities(t *testing.T) {
	host := testHost(t, framehost.Config{})
	service, _ := frame.NewContract[string]("example.same-name", "1")
	point, _ := frame.NewPoint[string, int]("example.same-name", "1")
	event, _ := frame.NewEvent[bool]("example.same-name", "1")
	testcheck.ErrorIs(t, host.Register(service, point, event, service, point, event), nil, "distinct contract kinds collided")
}

func TestDescriptorRegistrationPreservesGoTypeAdmission(t *testing.T) {
	for _, typedFirst := range []bool{false, true} {
		name := "descriptor first"
		if typedFirst {
			name = "typed first"
		}
		t.Run(name, func(t *testing.T) {
			host := testHost(t, framehost.Config{})
			text, err := frame.NewContract[string]("example.local-type", "1")
			testcheck.NoError(t, err)
			published := publishedDeclaration(t, text)
			registrations := []frame.Declaration{published, text}
			if typedFirst {
				registrations = []frame.Declaration{text, published}
			}
			for _, declaration := range registrations {
				testcheck.NoError(t, host.Register(declaration))
			}
			number, err := frame.NewContract[int](text.Ref().Name, text.Ref().Version)
			testcheck.NoError(t, err)
			testcheck.ErrorIs(t, host.Register(number), frame.ErrContractMismatch, "descriptor registration replaced the Go binding")
			plugin := installNative(t, host, "invalid", frame.Unit{
				Declaration: frame.UnitDeclaration{ID: "main", Profile: frame.NativeGo, Exports: []frame.ExportDeclaration{{Name: "value", Contract: text.Ref()}}},
				Setup: func(context.Context, frame.Setup) ([]frame.ExportValue, error) {
					return []frame.ExportValue{{Name: "value", Contract: text.Ref(), Value: 42}}, nil
				},
			})
			_, err = activate(t.Context(), host, exportRoots(source("invalid", plugin, "main", "value", text.Ref())))
			testcheck.ErrorIs(t, err, frame.ErrContractMismatch, "native value bypassed its local type")
		})
	}
}

func TestGoExportsRequireTheirLocalTypeBinding(t *testing.T) {
	contract, err := frame.NewContract[string]("example.required-go-type", "1")
	testcheck.NoError(t, err)
	driver := realmValueDriver{contract: contract}
	for _, profile := range []frame.Profile{frame.NativeGo, driver.Profile()} {
		t.Run(string(profile), func(t *testing.T) {
			host := testHost(t, framehost.Config{Drivers: []framehost.Driver{driver}})
			testcheck.NoError(t, host.Register(publishedDeclaration(t, contract)))
			unit := frame.Unit{Declaration: frame.UnitDeclaration{ID: "main", Profile: profile, Exports: []frame.ExportDeclaration{{Name: "value", Contract: contract.Ref()}}}}
			if profile == frame.NativeGo {
				unit.Setup = func(context.Context, frame.Setup) ([]frame.ExportValue, error) {
					return []frame.ExportValue{frame.Export("value", contract).Value("local value")}, nil
				}
			}
			plugin := installNative(t, host, "provider", unit)
			_, err := activate(t.Context(), host, exportRoots(source("provider", plugin, "main", "value", contract.Ref())))
			testcheck.ErrorIs(t, err, frame.ErrContractMismatch, "descriptor admitted an unbound Go value")
		})
	}
}

func publishedDeclaration(t *testing.T, local frame.Declaration) frame.Declaration {
	t.Helper()
	declaration, err := frame.ParseDeclaration(local.Ref(), local.Descriptor())
	testcheck.NoError(t, err)
	return declaration
}

func TestKnownCapabilityIsAdmittedBeforeBindingOrRegistration(t *testing.T) {
	method, err := frame.NewMethod[string, string](frame.MethodConfig{Name: "read", Kind: frame.Query})
	testcheck.NoError(t, err)
	capability, err := frame.NewCapability("test.admitted", method)
	testcheck.NoError(t, err)
	invalid := capability.Descriptor()
	invalid.Methods[0].Kind = frame.MethodKind("invented")
	malformed, err := json.Marshal(invalid)
	testcheck.NoError(t, err)
	for _, sample := range []struct {
		name       string
		reference  string
		descriptor []byte
	}{
		{name: "changed reference", reference: "test.other", descriptor: capability.Identity().Bytes()},
		{name: "invalid method", reference: "test.admitted", descriptor: malformed},
	} {
		t.Run(sample.name, func(t *testing.T) {
			ref := frame.ContractRef{Name: sample.reference, Version: "1", Kind: frame.ServiceKind, Mode: frame.PortableMode, Digest: framevalue.Hash(sample.descriptor)}
			_, err := frame.BindContract[any](ref, sample.descriptor)
			testcheck.ErrorIs(t, err, frame.ErrContractMismatch, "binding accepted an invalid capability")
			_, err = frame.ParseDeclaration(ref, sample.descriptor)
			testcheck.ErrorIs(t, err, frame.ErrContractMismatch, "registration accepted an invalid capability")
		})
	}
}

func TestRegistryExposesOnlyTheOriginalCallableIdentity(t *testing.T) {
	method, err := frame.NewMethod[string, string](frame.MethodConfig{Name: "read", Kind: frame.Query, Description: "Publisher documentation."})
	testcheck.NoError(t, err)
	original, err := frame.NewCapability("test.retained", method)
	testcheck.NoError(t, err)
	identity := original.Identity()
	for _, construction := range []string{"model", "descriptor"} {
		t.Run(construction, func(t *testing.T) {
			contract, err := frame.NewPortableContract[frame.Service]("1", original)
			testcheck.NoError(t, err)
			if construction == "descriptor" {
				descriptor := contract.Descriptor()
				contract, err = frame.BindContract[frame.Service](contract.Ref(), descriptor)
				testcheck.NoError(t, err)
				descriptor[0] = '!'
			}

			point, err := frame.NewPortablePoint[struct{}]("test.retained.members", "1", []byte(`true`), contract)
			testcheck.NoError(t, err)
			for _, descriptorFirst := range []bool{false, true} {
				host := testHost(t, framehost.Config{})
				if descriptorFirst {
					testcheck.NoError(t, host.Register(publishedDeclaration(t, contract)))
				}
				testcheck.NoError(t, host.Register(contract, point))
				for _, ref := range []frame.ContractRef{contract.Ref(), point.Ref()} {
					view, err := host.Capability(ref)
					if err != nil || view.Identity() != identity {
						t.Fatalf("registered identity changed: %v", err)
					}

					projection := view.Methods()
					projection[0] = frame.Method{}
					read, ok := view.Method(method.Name())
					if !ok || read.Identity() != method.Identity() {
						t.Fatal("read handle replaced the registered method")
					}
					testcheck.Equal(t, read.Descriptor().Description, "", "registered identity acquired publisher-only documentation")
				}
			}
			testcheck.Equal(t, original.Descriptor().Methods[0].Description, method.Descriptor().Description, "registration changed the publisher's documentation")
		})
	}
}

func TestForeignDescriptorCannotAcquireFrameCapabilitySemantics(t *testing.T) {
	descriptor := []byte(`{"protocol":"example","methods":["read"]}`)
	contract, err := frame.NewDescriptorContract[string]("example.foreign", "1", descriptor)
	testcheck.NoError(t, err)
	host := testHost(t, framehost.Config{})
	testcheck.NoError(t, host.Register(contract))
	_, err = host.Capability(contract.Ref())
	testcheck.ErrorIs(t, err, frame.ErrContractMismatch, "foreign descriptor acquired Frame semantics")
}

func TestPublishedNativeIdentityComesFromItsDeclaration(t *testing.T) {
	point, err := frame.NewPoint[string, int]("example.native-member", "1")
	testcheck.NoError(t, err)
	for _, change := range []struct {
		name  string
		alter func(*frame.ContractRef)
	}{
		{"name", func(ref *frame.ContractRef) { ref.Name = "example.other" }},
		{"version", func(ref *frame.ContractRef) { ref.Version = "2" }},
		{"kind", func(ref *frame.ContractRef) { ref.Kind = frame.ServiceKind }},
	} {
		t.Run(change.name, func(t *testing.T) {
			claim := point.Ref()
			change.alter(&claim)
			if _, err := frame.ParseDeclaration(claim, point.Descriptor()); !errors.Is(err, frame.ErrContractMismatch) {
				t.Fatalf("native descriptor admitted a different %s: %v", change.name, err)
			}
		})
	}
}

func TestMultiPointCaptureValidatesItsWholeReadSet(t *testing.T) {
	for _, change := range []string{"selected member", "unselected member", "empty point", "metadata", "unrelated point"} {
		t.Run(change, func(t *testing.T) {
			ctx := testContext(t)
			host := testHost(t, framehost.Config{})
			first, _ := frame.NewPoint[string, string]("example.first", "1")
			second, _ := frame.NewPoint[string, string]("example.second", "1")
			empty, _ := frame.NewPoint[string, string]("example.empty", "1")
			unrelated, _ := frame.NewPoint[string, string]("example.unrelated", "1")
			testcheck.NoError(t, host.Register(first, second, empty, unrelated))
			var instanceID string
			plugin := installNative(t, host, "points", frame.Unit{
				Declaration: frame.UnitDeclaration{ID: "main", Profile: frame.NativeGo, Exports: []frame.ExportDeclaration{
					{Name: "first", Contract: first.Ref()},
					{Name: "second", Contract: second.Ref()},
					{Name: "empty-seed", Contract: empty.Ref()},
					{Name: "unrelated-seed", Contract: unrelated.Ref()},
				}},
				Setup: func(_ context.Context, setup frame.Setup) ([]frame.ExportValue, error) {
					instanceID = setup.InstanceID()
					return []frame.ExportValue{
						frame.Offer("first", first).Value("selected", "first-value"),
						frame.Offer("other", first).Value("not selected", "unused-value"),
						frame.Offer("second", second).Value("selected", "second-value"),
						frame.Offer("empty-seed", empty).Value("seed", "empty-value"),
						frame.Offer("unrelated-seed", unrelated).Value("seed", "unrelated-value"),
					}, nil
				},
			})
			_, err := activate(ctx, host, exportRoots(source("points", plugin, "main", "first", first.Ref())))
			testcheck.NoError(t, err)
			seedSnapshot, err := host.Snapshot(ctx, "", empty.Ref())
			testcheck.NoError(t, err)
			seed, err := framehost.Candidates(seedSnapshot, empty)
			if err != nil || len(seed) != 1 {
				t.Fatalf("empty Point seed: %+v, %v", seed, err)
			}
			testcheck.NoError(t, host.Withdraw(ctx, seed[0].ID()))
			snapshot, err := host.Snapshot(ctx, "", first.Ref(), second.Ref(), empty.Ref())
			testcheck.NoError(t, err)
			firstCandidates, err := framehost.Candidates(snapshot, first)
			if err != nil || len(firstCandidates) != 2 {
				t.Fatalf("first Point: %+v, %v", firstCandidates, err)
			}
			secondCandidates, err := framehost.Candidates(snapshot, second)
			if err != nil || len(secondCandidates) != 1 {
				t.Fatalf("second Point: %+v, %v", secondCandidates, err)
			}
			firstSelection, err := framehost.Select(snapshot, first, "first@1", firstCandidates[0])
			testcheck.NoError(t, err)
			secondSelection, err := framehost.Select(snapshot, second, "second@1", secondCandidates[0])
			testcheck.NoError(t, err)
			emptySelection, err := framehost.Select(snapshot, empty, "none@1")
			testcheck.NoError(t, err)
			plan, err := framehost.Capture(snapshot, firstSelection.Ref(), secondSelection.Ref(), emptySelection.Ref())
			testcheck.NoError(t, err)
			switch change {
			case "selected member":
				err = host.Withdraw(ctx, secondCandidates[0].ID())
			case "unselected member":
				err = host.Withdraw(ctx, firstCandidates[1].ID())
			case "empty point":
				_, err = host.Publish(ctx, preparePublication(t, host, instanceID, frame.Offer("new-empty-member", empty).Value("new", "new-value")))
			case "metadata":
				testcheck.NoError(t, host.Withdraw(ctx, firstCandidates[1].ID()))
				_, err = host.Publish(ctx, preparePublication(t, host, instanceID, frame.Offer("other", first).Value("now preferred", "unused-value")))
			case "unrelated point":
				_, err = host.Publish(ctx, preparePublication(t, host, instanceID, frame.Offer("another-unrelated", unrelated).Value("new", "new-value")))
			}
			testcheck.NoError(t, err)
			committed := false
			commitErr := host.Admission().Admit(ctx, func(admitted context.Context) error {
				if _, err := host.ValidatePlanUnder(admitted, plan); err != nil {
					return err
				}
				committed = true
				return nil
			})
			scope, err := host.Admission().OpenScope(ctx, "whole-composition")
			testcheck.NoError(t, err)
			calls := 0
			useErr := host.WithUse(ctx, scope, plan, func(use framehost.Use) error {
				calls++
				if err := framehost.Borrow(ctx, use, firstSelection, func(_ context.Context, values []string) error {
					if len(values) != 1 || values[0] != "first-value" {
						t.Fatalf("first composition value: %+v", values)
					}
					return nil
				}); err != nil {
					return err
				}
				return framehost.Borrow(ctx, use, secondSelection, func(_ context.Context, values []string) error {
					if len(values) != 1 || values[0] != "second-value" {
						t.Fatalf("second composition value: %+v", values)
					}
					return nil
				})
			})
			if change == "unrelated point" {
				if commitErr != nil || useErr != nil || !committed || calls != 1 {
					t.Fatalf("unread Point invalidated composition: commit=%v, use=%v, committed=%v, calls=%d", commitErr, useErr, committed, calls)
				}
			} else if !errors.Is(commitErr, framehost.ErrStaleBinding) || !errors.Is(useErr, framehost.ErrStaleBinding) || committed || calls != 0 {
				t.Fatalf("part of a stale composition was admitted: commit=%v, use=%v, committed=%v, calls=%d", commitErr, useErr, committed, calls)
			}
		})
	}
}

type preparationFailure string

func (e preparationFailure) Error() string { return string(e) }

const metadataFailure preparationFailure = "original metadata callback failure"

type panickingMetadataEncoder struct{ framevalue.JSON }

func (panickingMetadataEncoder) MarshalJSONTo(*jsontext.Encoder) error { panic(metadataFailure) }

type panickingMetadataDecoder struct{ framevalue.JSON }

func (*panickingMetadataDecoder) UnmarshalJSON([]byte) error { panic(metadataFailure) }

func TestMetadataCallbacksConcludeOriginalPreparation(t *testing.T) {
	encoded, err := framevalue.ParseJSON([]byte(`"metadata"`))
	testcheck.NoError(t, err)
	t.Run("encoder panic", func(t *testing.T) {
		testMetadataPreparationFailure(t, panickingMetadataEncoder{encoded}, metadataFailure)
	})
	t.Run("decoder panic", func(t *testing.T) {
		testMetadataPreparationFailure(t, panickingMetadataDecoder{encoded}, metadataFailure)
	})
}

func metadataTestPoint[M any](t *testing.T, host framehost.Host) frame.Point[M, string] {
	t.Helper()
	descriptor := []byte(`{"protocol":"metadata-boundary"}`)
	service, err := frame.NewDescriptorContract[string]("metadata.value", "1", descriptor)
	testcheck.NoError(t, err)
	point, err := frame.NewPortablePoint[M]("metadata.point", "1", []byte(`true`), service)
	testcheck.NoError(t, err)
	testcheck.NoError(t, host.Register(service, point))
	return point
}

func testMetadataPreparationFailure[M any](t *testing.T, metadata M, cause error) {
	t.Helper()
	host := testHost(t, framehost.Config{})
	point := metadataTestPoint[M](t, host)
	var cleanups atomic.Int64
	plugin := installNative(t, host, "provider", frame.Unit{
		Declaration: frame.UnitDeclaration{ID: "main", Profile: frame.NativeGo, Exports: []frame.ExportDeclaration{{Name: "member", Contract: point.Ref()}}},
		Setup: func(_ context.Context, setup frame.Setup) ([]frame.ExportValue, error) {
			if _, err := setup.Cleanup("original provider", func() error { cleanups.Add(1); return nil }); err != nil {
				return nil, err
			}
			return []frame.ExportValue{frame.Offer("member", point).Value(metadata, "value")}, nil
		},
	})
	_, err := activate(testContext(t), host, exportRoots(source("provider", plugin, "main", "member", point.Ref())))
	testcheck.ErrorIs(t, err, cause, "metadata callback lost original preparation result")
	testcheck.NoError(t, host.WaitRetired(testContext(t), "provider"))
	testcheck.Equal(t, cleanups.Load(), 1, "failed preparation did not release its original resource once")
	snapshot, err := host.Snapshot(testContext(t), "", point.Ref())
	testcheck.NoError(t, err)
	candidates, err := framehost.Candidates(snapshot, point)
	if err != nil || len(candidates) != 0 {
		t.Fatalf("failed preparation published a partial contribution: %d, %v", len(candidates), err)
	}
}

type exportBatchDriver struct {
	output   []frame.ExportValue
	validate func(frame.ExportValue) error
	cleanups atomic.Int64
}

func (*exportBatchDriver) Profile() frame.Profile { return "test.export-validator" }

func (d *exportBatchDriver) Prepare(_ context.Context, setup framehost.Setup) ([]frame.ExportValue, error) {
	_, err := setup.Cleanup("original driver resource", func() error { d.cleanups.Add(1); return nil })
	return d.output, err
}

func (d *exportBatchDriver) ValidateExport(value frame.ExportValue) error {
	return d.validate(value)
}

func TestExportValidationSeesTheCompleteSetupResult(t *testing.T) {
	contract, err := frame.NewContract[any]("test.value", "1")
	testcheck.NoError(t, err)
	first := frame.Export("first", contract)
	second := frame.Export("second", contract)
	for _, tc := range []struct {
		name   string
		output []frame.ExportValue
		want   error
	}{
		{"missing declaration", []frame.ExportValue{first.Value("one")}, frame.ErrContractMismatch},
		{"nil implementation", []frame.ExportValue{first.Value("one"), second.Value((func())(nil))}, frame.ErrContractMismatch},
		{"duplicate name", []frame.ExportValue{first.Value("one"), first.Value("two")}, frame.ErrInvalid},
		{"validator panic", []frame.ExportValue{first.Value("one"), second.Value("two")}, metadataFailure},
		{"callback changes reversed result", []frame.ExportValue{second.Value("two"), first.Value("one")}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			driver := &exportBatchDriver{output: tc.output}
			var calls int
			driver.validate = func(export frame.ExportValue) error {
				calls++
				if tc.want != nil {
					panic(metadataFailure)
				}
				if calls == 1 {
					if export.Name != "first" || export.Value != "one" {
						return errors.New("validator did not receive declaration order")
					}
					driver.output[0] = first.Value("replacement")
				} else if export.Name != "second" || export.Value != "two" {
					return errors.New("validator received a replacement export")
				}
				return nil
			}
			host := testHost(t, framehost.Config{Drivers: []framehost.Driver{driver}})
			testcheck.NoError(t, host.Register(contract))
			unit := frame.UnitDeclaration{
				ID: "main", Profile: driver.Profile(),
				Exports: []frame.ExportDeclaration{first.Declaration(), second.Declaration()},
			}
			plugin := installNative(t, host, "provider", frame.Unit{Declaration: unit})
			_, err := activate(t.Context(), host, exportRoots(source("provider", plugin, "main", "first", contract.Ref())))
			testcheck.ErrorIs(t, err, tc.want, "activation")
			if tc.want == nil {
				if calls != 2 {
					t.Fatalf("validator calls = %d, want 2", calls)
				}
				return
			}
			if tc.want != metadataFailure && calls != 0 {
				t.Fatalf("invalid batch invoked %d validators", calls)
			}
			testcheck.NoError(t, host.WaitRetired(testContext(t), "provider"))
			testcheck.Equal(t, driver.cleanups.Load(), 1, "failed preparation cleanup count")
		})
	}
}

type observedMetadata struct {
	framevalue.JSON
	encodes *atomic.Int64
}

func (m observedMetadata) MarshalJSONTo(encoder *jsontext.Encoder) error {
	m.encodes.Add(1)
	return m.JSON.MarshalJSONTo(encoder)
}

func TestScopeFencedDuringSetupRefusesMetadataCallback(t *testing.T) {
	previous := runtime.GOMAXPROCS(1)
	defer runtime.GOMAXPROCS(previous)
	host := testHost(t, framehost.Config{})
	point := metadataTestPoint[observedMetadata](t, host)
	owner, grant := ownerAndScope(t, host)
	encoded, err := framevalue.ParseJSON([]byte(`"metadata"`))
	testcheck.NoError(t, err)
	var encodes atomic.Int64
	plugin := installNative(t, host, "provider", frame.Unit{
		Declaration: frame.UnitDeclaration{ID: "main", Profile: frame.NativeGo, Exports: []frame.ExportDeclaration{{Name: "member", Contract: point.Ref()}}},
		Setup: func(context.Context, frame.Setup) ([]frame.ExportValue, error) {
			host.Admission().FenceScope(grant.ID())
			return []frame.ExportValue{frame.Offer("member", point).Value(observedMetadata{JSON: encoded, encodes: &encodes}, "value")}, nil
		},
	})
	use, err := acquire(testContext(t), host, unitRoot(frame.UnitRef{InstallationID: "provider", Release: plugin.Revision(), UnitID: "main"}), framehost.UseConfig{Owner: owner, Scope: grant})
	if use.Valid() || !errors.Is(err, framehost.ErrFenced) || encodes.Load() != 0 {
		t.Fatalf("fenced preparation ran metadata code: use=%v, encodes=%d, error=%v", use, encodes.Load(), err)
	}
}

func TestAcquisitionRequiresReleaseBeforeOpening(t *testing.T) {
	host := testHost(t, framehost.Config{})
	plugin := installNative(t, host, "resources", frame.Unit{
		Declaration: frame.UnitDeclaration{ID: "main", Profile: frame.NativeGo},
		Setup: func(_ context.Context, setup frame.Setup) ([]frame.ExportValue, error) {
			_, _, err := frame.AcquireResource(setup, "connection", func(context.Context) (int, error) {
				t.Error("opened without a release function")
				return 0, errors.New("unexpected open")
			}, nil)
			return nil, err
		},
	})
	_, err := activate(t.Context(), host, unitRoot(frame.UnitRef{InstallationID: "resources", Release: plugin.Revision(), UnitID: "main"}))
	testcheck.ErrorIs(t, err, frame.ErrInvalid, "incomplete resource")
}

func TestSetupPublishesItsReturnedExports(t *testing.T) {
	ctx := testContext(t)
	host := testHost(t, framehost.Config{})
	contract, err := frame.NewContract[string]("setup.result", "1")
	testcheck.NoError(t, err)
	testcheck.NoError(t, host.Register(contract))
	first := frame.Export("first", contract)
	returned := frame.Export("returned", contract)
	var original frame.Setup
	var activations atomic.Int32
	plugin := installNative(t, host, "setup-result", frame.Unit{
		Declaration: frame.UnitDeclaration{
			ID: "main", Profile: frame.NativeGo,
			Exports: []frame.ExportDeclaration{first.Declaration(), returned.Declaration()},
		},
		Setup: func(_ context.Context, setup frame.Setup) ([]frame.ExportValue, error) {
			original = setup
			if err := setup.OnActivate(func(context.Context) error { activations.Add(1); return nil }); err != nil {
				return nil, err
			}
			setup = framehost.Setup{}
			return []frame.ExportValue{first.Value("first value"), returned.Value("returned value")}, nil
		},
	})
	firstSource := source("setup-result", plugin, "main", "first", contract.Ref())
	returnedSource := source("setup-result", plugin, "main", "returned", contract.Ref())
	binding, err := activate(ctx, host, exportRoots(firstSource, returnedSource))
	testcheck.ErrorIs(t, err, nil, "one Setup could not collect its whole result")
	if activations.Load() != 1 {
		t.Fatalf("original activation ran %d times", activations.Load())
	}
	owner, grant := ownerAndScope(t, host)
	use, err := host.Acquire(ctx, binding, framehost.UseConfig{Owner: owner, Scope: grant})
	testcheck.NoError(t, err)
	defer use.Close(context.Background())
	for _, expected := range []struct {
		source frame.ExportRef
		value  string
	}{{firstSource, "first value"}, {returnedSource, "returned value"}} {
		testcheck.NoError(t, framehost.BorrowExport(ctx, use, expected.source, func(_ context.Context, value string) error {
			if value != expected.value {
				t.Errorf("original result changed: %q", value)
			}
			return nil
		}))
	}
	testcheck.ErrorIs(t, original.OnActivate(func(context.Context) error { return nil }), frame.ErrClosed, "activation registration outlived the original call")
}

func TestSetupRejectsDuplicatesAcrossItsWholeResult(t *testing.T) {
	ctx := testContext(t)
	host := testHost(t, framehost.Config{})
	contract, err := frame.NewContract[string]("setup.duplicate", "1")
	testcheck.NoError(t, err)
	testcheck.NoError(t, host.Register(contract))
	output := frame.Export("value", contract)
	var activated, cleaned atomic.Int32
	plugin := installNative(t, host, "duplicate-result", frame.Unit{
		Declaration: frame.UnitDeclaration{
			ID: "main", Profile: frame.NativeGo,
			Exports: []frame.ExportDeclaration{output.Declaration()},
		},
		Setup: func(_ context.Context, setup frame.Setup) ([]frame.ExportValue, error) {
			if _, err := setup.Cleanup("original result", func() error { cleaned.Add(1); return nil }); err != nil {
				return nil, err
			}
			if err := setup.OnActivate(func(context.Context) error { activated.Add(1); return nil }); err != nil {
				return nil, err
			}
			return []frame.ExportValue{output.Value("first"), output.Value("second")}, nil
		},
	})
	_, err = activate(ctx, host, exportRoots(source("duplicate-result", plugin, "main", "value", contract.Ref())))
	testcheck.ErrorIs(t, err, frame.ErrInvalid, "duplicate was not refused at whole-result admission")
	testcheck.NoError(t, host.WaitRetired(ctx, "duplicate-result"))
	snapshot, err := host.Snapshot(ctx, "", contract.Ref())
	testcheck.NoError(t, err)
	candidates, err := snapshot.Candidates(contract.Ref())
	if err != nil || len(candidates) != 0 || activated.Load() != 0 || cleaned.Load() != 1 {
		t.Fatalf("refused result escaped its original preparation: candidates=%d activations=%d cleanups=%d error=%v", len(candidates), activated.Load(), cleaned.Load(), err)
	}
}

func TestInterruptedSetupSealsItsWholeResult(t *testing.T) {
	cause := errors.New("original setup result interrupted")
	for _, interruption := range []struct {
		name string
		run  func() error
	}{
		{name: "error", run: func() error { return cause }},
		{name: "panic", run: func() error { panic(cause) }},
	} {
		t.Run(interruption.name, func(t *testing.T) {
			ctx := testContext(t)
			host := testHost(t, framehost.Config{})
			contract, err := frame.NewContract[string]("setup.interrupted", "1")
			testcheck.NoError(t, err)
			testcheck.NoError(t, host.Register(contract))
			output := frame.Export("value", contract)
			var original frame.Setup
			var activated, cleaned atomic.Int32
			unit := frame.Unit{
				Declaration: frame.UnitDeclaration{
					ID: "main", Profile: frame.NativeGo,
					Exports: []frame.ExportDeclaration{output.Declaration()},
				},
				Setup: func(_ context.Context, setup frame.Setup) ([]frame.ExportValue, error) {
					original = setup
					if _, err := setup.Cleanup("original preparation", func() error { cleaned.Add(1); return nil }); err != nil {
						return nil, err
					}
					if err := setup.OnActivate(func(context.Context) error { activated.Add(1); return nil }); err != nil {
						return nil, err
					}
					return []frame.ExportValue{output.Value("original value")}, interruption.run()
				},
			}
			plugin := installNative(t, host, "interrupted-result", unit)
			_, err = activate(ctx, host, exportRoots(source("interrupted-result", plugin, "main", "value", contract.Ref())))
			testcheck.ErrorIs(t, err, cause, "original interruption did not conclude preparation")
			testcheck.NoError(t, host.WaitRetired(ctx, "interrupted-result"))
			if activated.Load() != 0 || cleaned.Load() != 1 {
				t.Fatalf("interruption changed the original exit: activations=%d cleanups=%d", activated.Load(), cleaned.Load())
			}
			testcheck.ErrorIs(t, original.OnActivate(func(context.Context) error { return nil }), frame.ErrClosed, "ended result accepted another activation")
		})
	}
}
