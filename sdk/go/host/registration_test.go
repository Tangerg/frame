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
	"github.com/Tangerg/frame/sdk/go"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	"github.com/Tangerg/frame/sdk/go/value"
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
	service, err := framehost.NewContract[string]("example.original", "1")
	testcheck.NoError(t, err)
	testcheck.ErrorIs(t, host.Register(service, framehost.Contract[string]{}), frame.ErrInvalid, "registered unissued declaration")
	testcheck.ErrorIs(t, host.Register(service, (*framehost.Contract[string])(nil)), frame.ErrInvalid, "registered nil declaration pointer")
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
	contract, err := framehost.NewContract[any]("example.present", "1")
	testcheck.NoError(t, err)
	testcheck.NoError(t, host.Register(contract))
	plugin := installNative(t, host, "absent-value", framehost.Unit{
		Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo, Exports: []framehost.ExportDeclaration{{Name: "actual", Contract: contract.Ref()}}},
		Setup: func(context.Context, framehost.Setup) ([]framehost.ExportValue, error) {
			return []framehost.ExportValue{framehost.Export("actual", contract).Value(nil)}, nil
		},
	})
	_, err = host.Activate(t.Context(), source("absent-value", plugin, "main", "actual", contract.Ref()))
	testcheck.ErrorIs(t, err, frame.ErrContractMismatch, "nil was published as an actual service")
}

func TestPortableExportsRequireTheDeclaredServiceBinding(t *testing.T) {
	method, err := frame.NewMethod[string, string](frame.MethodConfig{Name: "read", Kind: frame.Query})
	testcheck.NoError(t, err)
	declared, err := frame.NewCapability("test.documents", method)
	testcheck.NoError(t, err)
	contract, err := framehost.NewPortableContract[frame.Service]("1", declared)
	testcheck.NoError(t, err)
	point, err := framehost.NewPortablePoint[struct{}]("test.members", "1", []byte("true"), contract)
	testcheck.NoError(t, err)
	other, err := frame.NewCapability("test.receipts", method)
	testcheck.NoError(t, err)
	wrong, err := frame.Implement(other, method.Handle(func(_ context.Context, invocation frame.Invocation) (value.JSON, error) {
		return invocation.Input(), nil
	}))
	testcheck.NoError(t, err)
	for _, export := range []framehost.ExportValue{
		framehost.Export("empty", contract).Value(frame.Service{}),
		framehost.Export("wrong", contract).Value(wrong),
		framehost.Offer("contribution", point).Value(struct{}{}, wrong),
	} {
		t.Run(export.Name, func(t *testing.T) {
			host := testHost(t, framehost.Config{})
			testcheck.NoError(t, host.Register(contract, point))
			plugin := installNative(t, host, "provider", framehost.Unit{
				Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo, Exports: []framehost.ExportDeclaration{export.ExportDeclaration}},
				Setup: func(context.Context, framehost.Setup) ([]framehost.ExportValue, error) {
					return []framehost.ExportValue{export}, nil
				},
			})
			_, err := host.Activate(t.Context(), source("provider", plugin, "main", export.Name, export.Contract))
			testcheck.ErrorIs(t, err, frame.ErrContractMismatch, "incorrect service published")
		})
	}
}

func TestContractBatchRejectsConflictsWithoutPartialRegistration(t *testing.T) {
	text, _ := framehost.NewContract[string]("example.batch", "1")
	number, _ := framehost.NewContract[int]("example.batch", "1")
	point, _ := framehost.NewPoint[string, string]("example.batch", "1")
	pointMetadata, _ := framehost.NewPoint[int, string]("example.batch", "1")
	pointValue, _ := framehost.NewPoint[string, int]("example.batch", "1")
	event, _ := framehost.NewEvent[string]("example.batch", "1")
	eventPayload, _ := framehost.NewEvent[int]("example.batch", "1")
	portable := func(descriptor string) framehost.Contract[string] {
		value, err := framehost.NewDescriptorContract[string]("example.batch", "1", []byte(descriptor))
		testcheck.NoError(t, err)
		return value
	}
	for _, test := range []struct {
		name   string
		first  framehost.Declaration
		second framehost.Declaration
	}{
		{"native service type", text, number},
		{"point metadata type", point, pointMetadata},
		{"point value type", point, pointValue},
		{"event payload type", event, eventPayload},
		{"portable descriptor", portable(`{"method":"one"}`), portable(`{"method":"two"}`)},
		{"execution mode", text, portable(`{"method":"portable"}`)},
	} {
		t.Run(test.name, func(t *testing.T) {
			host := testHost(t, framehost.Config{})
			unrelated, _ := framehost.NewContract[string]("example.unrelated", "1")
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
	service, _ := framehost.NewContract[string]("example.same-name", "1")
	point, _ := framehost.NewPoint[string, int]("example.same-name", "1")
	event, _ := framehost.NewEvent[bool]("example.same-name", "1")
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
			text, err := framehost.NewContract[string]("example.local-type", "1")
			testcheck.NoError(t, err)
			published := publishedDeclaration(t, text)
			registrations := []framehost.Declaration{published, text}
			if typedFirst {
				registrations = []framehost.Declaration{text, published}
			}
			for _, declaration := range registrations {
				testcheck.NoError(t, host.Register(declaration))
			}
			number, err := framehost.NewContract[int](text.Ref().Name, text.Ref().Version)
			testcheck.NoError(t, err)
			testcheck.ErrorIs(t, host.Register(number), frame.ErrContractMismatch, "descriptor registration replaced the Go binding")
			plugin := installNative(t, host, "invalid", framehost.Unit{
				Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo, Exports: []framehost.ExportDeclaration{{Name: "value", Contract: text.Ref()}}},
				Setup: func(context.Context, framehost.Setup) ([]framehost.ExportValue, error) {
					return []framehost.ExportValue{{Name: "value", Contract: text.Ref(), Value: 42}}, nil
				},
			})
			_, err = host.Activate(t.Context(), source("invalid", plugin, "main", "value", text.Ref()))
			testcheck.ErrorIs(t, err, frame.ErrContractMismatch, "native value bypassed its local type")
		})
	}
}

func TestGoExportsRequireTheirLocalTypeBinding(t *testing.T) {
	contract, err := framehost.NewContract[string]("example.required-go-type", "1")
	testcheck.NoError(t, err)
	driver := realmValueDriver{contract: contract}
	for _, profile := range []framehost.Profile{framehost.NativeGo, driver.Profile()} {
		t.Run(string(profile), func(t *testing.T) {
			host := testHost(t, framehost.Config{Drivers: []framehost.Driver{driver}})
			testcheck.NoError(t, host.Register(publishedDeclaration(t, contract)))
			unit := framehost.Unit{Declaration: framehost.UnitDeclaration{ID: "main", Profile: profile, Exports: []framehost.ExportDeclaration{{Name: "value", Contract: contract.Ref()}}}}
			if profile == framehost.NativeGo {
				unit.Setup = func(context.Context, framehost.Setup) ([]framehost.ExportValue, error) {
					return []framehost.ExportValue{framehost.Export("value", contract).Value("local value")}, nil
				}
			}
			plugin := installNative(t, host, "provider", unit)
			_, err := host.Activate(t.Context(), source("provider", plugin, "main", "value", contract.Ref()))
			testcheck.ErrorIs(t, err, frame.ErrContractMismatch, "descriptor admitted an unbound Go value")
		})
	}
}

func publishedDeclaration(t *testing.T, local framehost.Declaration) framehost.Declaration {
	t.Helper()
	declaration, err := framehost.ParseDeclaration(local.Ref(), local.Descriptor())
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
	}{{"changed reference", "test.other", capability.Identity().Bytes()}, {"invalid method", "test.admitted", malformed}} {
		t.Run(sample.name, func(t *testing.T) {
			ref := framehost.ContractRef{Name: sample.reference, Version: "1", Kind: framehost.ServiceKind, Mode: framehost.PortableMode, Digest: value.Hash(sample.descriptor)}
			_, err := framehost.BindContract[any](ref, sample.descriptor)
			testcheck.ErrorIs(t, err, frame.ErrContractMismatch, "binding accepted an invalid capability")
			_, err = framehost.ParseDeclaration(ref, sample.descriptor)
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
			contract, err := framehost.NewPortableContract[frame.Service]("1", original)
			testcheck.NoError(t, err)
			if construction == "descriptor" {
				descriptor := contract.Descriptor()
				contract, err = framehost.BindContract[frame.Service](contract.Ref(), descriptor)
				testcheck.NoError(t, err)
				descriptor[0] = '!'
			}

			point, err := framehost.NewPortablePoint[struct{}]("test.retained.members", "1", []byte(`true`), contract)
			testcheck.NoError(t, err)
			for _, descriptorFirst := range []bool{false, true} {
				host := testHost(t, framehost.Config{})
				if descriptorFirst {
					testcheck.NoError(t, host.Register(publishedDeclaration(t, contract)))
				}
				testcheck.NoError(t, host.Register(contract, point))
				for _, ref := range []framehost.ContractRef{contract.Ref(), point.Ref()} {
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
	contract, err := framehost.NewDescriptorContract[string]("example.foreign", "1", descriptor)
	testcheck.NoError(t, err)
	host := testHost(t, framehost.Config{})
	testcheck.NoError(t, host.Register(contract))
	_, err = host.Capability(contract.Ref())
	testcheck.ErrorIs(t, err, frame.ErrContractMismatch, "foreign descriptor acquired Frame semantics")
}

func TestPublishedNativeIdentityComesFromItsDeclaration(t *testing.T) {
	point, err := framehost.NewPoint[string, int]("example.native-member", "1")
	testcheck.NoError(t, err)
	for _, change := range []struct {
		name  string
		alter func(*framehost.ContractRef)
	}{
		{"name", func(ref *framehost.ContractRef) { ref.Name = "example.other" }},
		{"version", func(ref *framehost.ContractRef) { ref.Version = "2" }},
		{"kind", func(ref *framehost.ContractRef) { ref.Kind = framehost.ServiceKind }},
	} {
		t.Run(change.name, func(t *testing.T) {
			claim := point.Ref()
			change.alter(&claim)
			if _, err := framehost.ParseDeclaration(claim, point.Descriptor()); !errors.Is(err, frame.ErrContractMismatch) {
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
			first, _ := framehost.NewPoint[string, string]("example.first", "1")
			second, _ := framehost.NewPoint[string, string]("example.second", "1")
			empty, _ := framehost.NewPoint[string, string]("example.empty", "1")
			unrelated, _ := framehost.NewPoint[string, string]("example.unrelated", "1")
			testcheck.NoError(t, host.Register(first, second, empty, unrelated))
			var instanceID string
			plugin := installNative(t, host, "points", framehost.Unit{
				Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo, Exports: []framehost.ExportDeclaration{
					{Name: "first", Contract: first.Ref()},
					{Name: "second", Contract: second.Ref()},
					{Name: "empty-seed", Contract: empty.Ref()},
					{Name: "unrelated-seed", Contract: unrelated.Ref()},
				}},
				Setup: func(_ context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
					instanceID = setup.InstanceID()
					return []framehost.ExportValue{
						framehost.Offer("first", first).Value("selected", "first-value"),
						framehost.Offer("other", first).Value("not selected", "unused-value"),
						framehost.Offer("second", second).Value("selected", "second-value"),
						framehost.Offer("empty-seed", empty).Value("seed", "empty-value"),
						framehost.Offer("unrelated-seed", unrelated).Value("seed", "unrelated-value"),
					}, nil
				},
			})
			_, err := host.Activate(ctx, source("points", plugin, "main", "first", first.Ref()))
			testcheck.NoError(t, err)
			seedSnapshot, err := host.Snapshot(ctx, empty.Ref())
			testcheck.NoError(t, err)
			seed, err := framehost.Candidates(seedSnapshot, empty)
			if err != nil || len(seed) != 1 {
				t.Fatalf("empty Point seed: %+v, %v", seed, err)
			}
			testcheck.NoError(t, host.Withdraw(ctx, seed[0].ID()))
			snapshot, err := host.Snapshot(ctx, first.Ref(), second.Ref(), empty.Ref())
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
				_, err = host.Publish(ctx, "empty-added", preparePublication(t, host, instanceID, framehost.Offer("new-empty-member", empty).Value("new", "new-value")))
			case "metadata":
				// Membership metadata is immutable. A revision publishes a new
				// member under the same logical source after withdrawing the old.
				testcheck.NoError(t, host.Withdraw(ctx, firstCandidates[1].ID()))
				_, err = host.Publish(ctx, "metadata-revised", preparePublication(t, host, instanceID, framehost.Offer("other", first).Value("now preferred", "unused-value")))
			case "unrelated point":
				_, err = host.Publish(ctx, "unrelated-added", preparePublication(t, host, instanceID, framehost.Offer("another-unrelated", unrelated).Value("new", "new-value")))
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

type panickingMetadataEncoder struct{ value.JSON }

func (panickingMetadataEncoder) MarshalJSONTo(*jsontext.Encoder) error { panic(metadataFailure) }

type panickingMetadataDecoder struct{ value.JSON }

func (*panickingMetadataDecoder) UnmarshalJSON([]byte) error { panic(metadataFailure) }

func TestMetadataCallbacksConcludeOriginalPreparation(t *testing.T) {
	encoded, err := value.ParseJSON([]byte(`"metadata"`))
	testcheck.NoError(t, err)
	t.Run("encoder panic", func(t *testing.T) {
		testMetadataPreparationFailure(t, panickingMetadataEncoder{encoded}, metadataFailure)
	})
	t.Run("decoder panic", func(t *testing.T) {
		testMetadataPreparationFailure(t, panickingMetadataDecoder{encoded}, metadataFailure)
	})
}

func metadataTestPoint[M any](t *testing.T, host framehost.Host) framehost.Point[M, string] {
	t.Helper()
	descriptor := []byte(`{"protocol":"metadata-boundary"}`)
	service, err := framehost.NewDescriptorContract[string]("metadata.value", "1", descriptor)
	testcheck.NoError(t, err)
	point, err := framehost.NewPortablePoint[M]("metadata.point", "1", []byte(`true`), service)
	testcheck.NoError(t, err)
	testcheck.NoError(t, host.Register(service, point))
	return point
}

func testMetadataPreparationFailure[M any](t *testing.T, metadata M, cause error) {
	t.Helper()
	host := testHost(t, framehost.Config{})
	point := metadataTestPoint[M](t, host)
	var cleanups atomic.Int64
	plugin := installNative(t, host, "provider", framehost.Unit{
		Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo, Exports: []framehost.ExportDeclaration{{Name: "member", Contract: point.Ref()}}},
		Setup: func(_ context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
			if _, err := setup.Cleanup("original provider", func() error { cleanups.Add(1); return nil }); err != nil {
				return nil, err
			}
			return []framehost.ExportValue{framehost.Offer("member", point).Value(metadata, "value")}, nil
		},
	})
	_, err := host.Activate(testContext(t), source("provider", plugin, "main", "member", point.Ref()))
	testcheck.ErrorIs(t, err, cause, "metadata callback lost original preparation result")
	testcheck.NoError(t, host.WaitRetired(testContext(t), "provider"))
	testcheck.Equal(t, cleanups.Load(), 1, "failed preparation did not release its original resource once")
	snapshot, err := host.Snapshot(testContext(t), point.Ref())
	testcheck.NoError(t, err)
	candidates, err := framehost.Candidates(snapshot, point)
	if err != nil || len(candidates) != 0 {
		t.Fatalf("failed preparation published a partial contribution: %d, %v", len(candidates), err)
	}
}

type exportBatchDriver struct {
	output   []framehost.ExportValue
	validate func(framehost.ExportValue) error
	cleanups atomic.Int64
}

func (*exportBatchDriver) Profile() framehost.Profile { return "test.export-validator" }
func (d *exportBatchDriver) Prepare(_ context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
	_, err := setup.Cleanup("original driver resource", func() error { d.cleanups.Add(1); return nil })
	return d.output, err
}
func (d *exportBatchDriver) ValidateExport(_ string, value framehost.ExportValue) error {
	return d.validate(value)
}

func TestExportValidationSeesTheCompleteSetupResult(t *testing.T) {
	contract, err := framehost.NewContract[any]("test.value", "1")
	testcheck.NoError(t, err)
	first := framehost.Export("first", contract)
	second := framehost.Export("second", contract)
	for _, tc := range []struct {
		name   string
		output []framehost.ExportValue
		want   error
	}{
		{"missing declaration", []framehost.ExportValue{first.Value("one")}, frame.ErrContractMismatch},
		{"nil implementation", []framehost.ExportValue{first.Value("one"), second.Value((func())(nil))}, frame.ErrContractMismatch},
		{"duplicate name", []framehost.ExportValue{first.Value("one"), first.Value("two")}, frame.ErrInvalid},
		{"validator panic", []framehost.ExportValue{first.Value("one"), second.Value("two")}, metadataFailure},
		{"callback changes reversed result", []framehost.ExportValue{second.Value("two"), first.Value("one")}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			driver := &exportBatchDriver{output: tc.output}
			var calls int
			driver.validate = func(export framehost.ExportValue) error {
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
			unit := framehost.UnitDeclaration{
				ID: "main", Profile: driver.Profile(),
				Exports: []framehost.ExportDeclaration{first.Declaration(), second.Declaration()},
			}
			plugin := installNative(t, host, "provider", framehost.Unit{Declaration: unit})
			_, err := host.Activate(t.Context(), source("provider", plugin, "main", "first", contract.Ref()))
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
	value.JSON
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
	encoded, err := value.ParseJSON([]byte(`"metadata"`))
	testcheck.NoError(t, err)
	var encodes atomic.Int64
	plugin := installNative(t, host, "provider", framehost.Unit{
		Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo, Exports: []framehost.ExportDeclaration{{Name: "member", Contract: point.Ref()}}},
		Setup: func(context.Context, framehost.Setup) ([]framehost.ExportValue, error) {
			host.Admission().FenceScope(grant.ID())
			return []framehost.ExportValue{framehost.Offer("member", point).Value(observedMetadata{JSON: encoded, encodes: &encodes}, "value")}, nil
		},
	})
	use, err := host.AcquireUnit(testContext(t), "", framehost.UnitRef{InstallationID: "provider", Release: plugin.Revision(), UnitID: "main"}, framehost.UseConfig{Owner: owner, Scope: grant})
	if use.Valid() || err == nil || encodes.Load() != 0 {
		t.Fatalf("fenced preparation ran metadata code: use=%v, encodes=%d, error=%v", use, encodes.Load(), err)
	}
}

func TestAcquisitionRequiresReleaseBeforeOpening(t *testing.T) {
	host := testHost(t, framehost.Config{})
	plugin := installNative(t, host, "resources", framehost.Unit{
		Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo},
		Setup: func(_ context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
			_, _, err := framehost.AcquireResource(setup, "connection", func(context.Context) (int, error) {
				t.Error("opened without a release function")
				return 0, errors.New("unexpected open")
			}, nil)
			return nil, err
		},
	})
	_, err := host.ActivateUnit(t.Context(), "", framehost.UnitRef{InstallationID: "resources", Release: plugin.Revision(), UnitID: "main"})
	testcheck.ErrorIs(t, err, frame.ErrInvalid, "incomplete resource")
}

func TestSetupPublishesItsReturnedExports(t *testing.T) {
	ctx := testContext(t)
	host := testHost(t, framehost.Config{})
	contract, err := framehost.NewContract[string]("setup.result", "1")
	testcheck.NoError(t, err)
	testcheck.NoError(t, host.Register(contract))
	first := framehost.Export("first", contract)
	returned := framehost.Export("returned", contract)
	var original framehost.Setup
	var activations atomic.Int32
	plugin := installNative(t, host, "setup-result", framehost.Unit{
		Declaration: framehost.UnitDeclaration{
			ID: "main", Profile: framehost.NativeGo,
			Exports: []framehost.ExportDeclaration{first.Declaration(), returned.Declaration()},
		},
		Setup: func(_ context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
			original = setup
			if err := setup.OnActivate(func(context.Context) error { activations.Add(1); return nil }); err != nil {
				return nil, err
			}
			setup = framehost.Setup{}
			return []framehost.ExportValue{first.Value("first value"), returned.Value("returned value")}, nil
		},
	})
	firstSource := source("setup-result", plugin, "main", "first", contract.Ref())
	returnedSource := source("setup-result", plugin, "main", "returned", contract.Ref())
	binding, err := host.Activate(ctx, firstSource, returnedSource)
	testcheck.ErrorIs(t, err, nil, "one Setup could not collect its whole result")
	if activations.Load() != 1 {
		t.Fatalf("original activation ran %d times", activations.Load())
	}
	owner, grant := ownerAndScope(t, host)
	use, err := host.Acquire(ctx, binding, framehost.UseConfig{Owner: owner, Scope: grant})
	testcheck.NoError(t, err)
	defer use.Close(context.Background())
	for _, expected := range []struct {
		source framehost.ExportRef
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
	contract, err := framehost.NewContract[string]("setup.duplicate", "1")
	testcheck.NoError(t, err)
	testcheck.NoError(t, host.Register(contract))
	output := framehost.Export("value", contract)
	var activated, cleaned atomic.Int32
	plugin := installNative(t, host, "duplicate-result", framehost.Unit{
		Declaration: framehost.UnitDeclaration{
			ID: "main", Profile: framehost.NativeGo,
			Exports: []framehost.ExportDeclaration{output.Declaration()},
		},
		Setup: func(_ context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
			if _, err := setup.Cleanup("original result", func() error { cleaned.Add(1); return nil }); err != nil {
				return nil, err
			}
			if err := setup.OnActivate(func(context.Context) error { activated.Add(1); return nil }); err != nil {
				return nil, err
			}
			return []framehost.ExportValue{output.Value("first"), output.Value("second")}, nil
		},
	})
	_, err = host.Activate(ctx, source("duplicate-result", plugin, "main", "value", contract.Ref()))
	testcheck.ErrorIs(t, err, frame.ErrInvalid, "duplicate was not refused at whole-result admission")
	testcheck.NoError(t, host.WaitRetired(ctx, "duplicate-result"))
	snapshot, err := host.Snapshot(ctx, contract.Ref())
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
			contract, err := framehost.NewContract[string]("setup.interrupted", "1")
			testcheck.NoError(t, err)
			testcheck.NoError(t, host.Register(contract))
			output := framehost.Export("value", contract)
			var original framehost.Setup
			var activated, cleaned atomic.Int32
			unit := framehost.Unit{
				Declaration: framehost.UnitDeclaration{
					ID: "main", Profile: framehost.NativeGo,
					Exports: []framehost.ExportDeclaration{output.Declaration()},
				},
				Setup: func(_ context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
					original = setup
					if _, err := setup.Cleanup("original preparation", func() error { cleaned.Add(1); return nil }); err != nil {
						return nil, err
					}
					if err := setup.OnActivate(func(context.Context) error { activated.Add(1); return nil }); err != nil {
						return nil, err
					}
					return []framehost.ExportValue{output.Value("original value")}, interruption.run()
				},
			}
			plugin := installNative(t, host, "interrupted-result", unit)
			_, err = host.Activate(ctx, source("interrupted-result", plugin, "main", "value", contract.Ref()))
			testcheck.ErrorIs(t, err, cause, "original interruption did not conclude preparation")
			testcheck.NoError(t, host.WaitRetired(ctx, "interrupted-result"))
			if activated.Load() != 0 || cleaned.Load() != 1 {
				t.Fatalf("interruption changed the original exit: activations=%d cleanups=%d", activated.Load(), cleaned.Load())
			}
			testcheck.ErrorIs(t, original.OnActivate(func(context.Context) error { return nil }), frame.ErrClosed, "ended result accepted another activation")
		})
	}
}
