package host_test

import (
	"context"
	"errors"
	"testing"

	"github.com/Tangerg/frame/sdk/go"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	"github.com/Tangerg/frame/sdk/go/remote"
)

func TestDriverRegistrationRequiresAnInstance(t *testing.T) {
	host := testHost(t, framehost.Config{})
	for _, driver := range []framehost.Driver{(*remote.Driver)(nil), nil} {
		if err := host.RegisterDriver(driver); !errors.Is(err, frame.ErrInvalid) {
			t.Errorf("registered absent driver: %v", err)
		}
		created, err := framehost.New(t.Context(), framehost.Config{Drivers: []framehost.Driver{driver}})
		if created.Valid() {
			_, _ = created.Close(t.Context())
		}
		if created.Valid() || !errors.Is(err, frame.ErrInvalid) {
			t.Errorf("constructed host with absent driver: valid=%t, err=%v", created.Valid(), err)
		}
	}
	if _, exists := host.Driver(remote.Profile); exists {
		t.Fatal("absent driver occupied its execution profile")
	}
}

func TestDeclarationRegistrationRejectsNilHandleAtomically(t *testing.T) {
	host := testHost(t, framehost.Config{})
	service, err := framehost.NewContract[string]("example.original", "1")
	if err != nil {
		t.Fatal(err)
	}
	var missing *framehost.Contract[string]
	if err := host.Register(service, missing); !errors.Is(err, frame.ErrInvalid) {
		t.Fatalf("registered absent declaration: %v", err)
	}
	if _, err := host.ValueContract(service.Ref()); !errors.Is(err, frame.ErrContractMismatch) {
		t.Fatalf("failed registration left the first contract in the registry: %v", err)
	}
}

func TestFailedHostConstructionDoesNotRegisterPartialBusinessOwners(t *testing.T) {
	admission := framehost.NewAdmission()
	owner := ownerHolding("consumer.original")
	if host, err := framehost.New(t.Context(), framehost.Config{Authority: admission, UseOwners: []framehost.UseOwner{owner, {ID: "consumer.incomplete"}}}); host.Valid() || !errors.Is(err, frame.ErrInvalid) {
		t.Fatalf("invalid construction was accepted: %v, %v", host, err)
	}
	if err := admission.RegisterUseOwner(owner); err != nil {
		t.Fatalf("failed constructor left another registered authority: %v", err)
	}
}

func TestActualExportsRejectNilValues(t *testing.T) {
	host := testHost(t, framehost.Config{})
	contract, err := framehost.NewContract[any]("example.present", "1")
	if err != nil {
		t.Fatal(err)
	}
	if err := host.Register(contract); err != nil {
		t.Fatal(err)
	}
	plugin := installNative(t, host, "absent-value", framehost.Unit{
		Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo, Exports: []framehost.ExportDeclaration{{Name: "actual", Contract: contract.Ref()}}},
		Setup: func(context.Context, framehost.Setup) ([]framehost.ExportValue, error) {
			return []framehost.ExportValue{framehost.Export("actual", contract).Value(nil)}, nil
		},
	})
	if _, err := host.Activate(t.Context(), source("absent-value", plugin, "main", "actual", contract.Ref())); !errors.Is(err, frame.ErrContractMismatch) {
		t.Fatalf("nil was published as an actual service: %v", err)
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
		if err != nil {
			t.Fatal(err)
		}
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
			if err := host.Register(unrelated, test.first, test.second); !errors.Is(err, frame.ErrContractMismatch) {
				t.Fatalf("conflicting batch was admitted: %v", err)
			}
			if _, err := host.ValueContract(unrelated.Ref()); !errors.Is(err, frame.ErrContractMismatch) {
				t.Fatalf("failed batch partially registered a declaration: %v", err)
			}
			if err := host.Register(test.second, test.second); err != nil {
				t.Fatalf("failed batch retained its first declaration: %v", err)
			}
			if test.first.Ref() != test.second.Ref() {
				if _, err := host.ValueContract(test.first.Ref()); !errors.Is(err, frame.ErrContractMismatch) {
					t.Fatalf("nominal key admitted an unregistered reference: %v", err)
				}
			}
			if err := host.Register(test.first); !errors.Is(err, frame.ErrContractMismatch) {
				t.Fatalf("sequential registration differs from batch admission: %v", err)
			}
		})
	}
}

func TestContractKindsKeepIndependentNominalIdentities(t *testing.T) {
	host := testHost(t, framehost.Config{})
	service, _ := framehost.NewContract[string]("example.same-name", "1")
	point, _ := framehost.NewPoint[string, int]("example.same-name", "1")
	event, _ := framehost.NewEvent[bool]("example.same-name", "1")
	if err := host.Register(service, point, event, service, point, event); err != nil {
		t.Fatalf("distinct contract kinds collided: %v", err)
	}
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
			if err != nil {
				t.Fatal(err)
			}
			published := publishedDeclaration(t, text)
			registrations := []framehost.Declaration{published, text}
			if typedFirst {
				registrations = []framehost.Declaration{text, published}
			}
			for _, declaration := range registrations {
				if err := host.Register(declaration); err != nil {
					t.Fatal(err)
				}
			}
			number, err := framehost.NewContract[int](text.Ref().Name, text.Ref().Version)
			if err != nil {
				t.Fatal(err)
			}
			if err := host.Register(number); !errors.Is(err, frame.ErrContractMismatch) {
				t.Fatalf("descriptor registration replaced the Go binding: %v", err)
			}
			plugin := installNative(t, host, "invalid", framehost.Unit{
				Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo, Exports: []framehost.ExportDeclaration{{Name: "value", Contract: text.Ref()}}},
				Setup: func(context.Context, framehost.Setup) ([]framehost.ExportValue, error) {
					return []framehost.ExportValue{{Name: "value", Contract: text.Ref(), Value: 42}}, nil
				},
			})
			if _, err := host.Activate(t.Context(), source("invalid", plugin, "main", "value", text.Ref())); !errors.Is(err, frame.ErrContractMismatch) {
				t.Fatalf("native value bypassed its local type: %v", err)
			}
		})
	}
}

func TestGoExportsRequireTheirLocalTypeBinding(t *testing.T) {
	contract, err := framehost.NewContract[string]("example.required-go-type", "1")
	if err != nil {
		t.Fatal(err)
	}
	driver := realmValueDriver{contract: contract}
	for _, profile := range []framehost.Profile{framehost.NativeGo, driver.Profile()} {
		t.Run(string(profile), func(t *testing.T) {
			host := testHost(t, framehost.Config{Drivers: []framehost.Driver{driver}})
			if err := host.Register(publishedDeclaration(t, contract)); err != nil {
				t.Fatal(err)
			}
			unit := framehost.Unit{Declaration: framehost.UnitDeclaration{ID: "main", Profile: profile, Exports: []framehost.ExportDeclaration{{Name: "value", Contract: contract.Ref()}}}}
			if profile == framehost.NativeGo {
				unit.Setup = func(context.Context, framehost.Setup) ([]framehost.ExportValue, error) {
					return []framehost.ExportValue{framehost.Export("value", contract).Value("local value")}, nil
				}
			}
			plugin := installNative(t, host, "provider", unit)
			if _, err := host.Activate(t.Context(), source("provider", plugin, "main", "value", contract.Ref())); !errors.Is(err, frame.ErrContractMismatch) {
				t.Fatalf("descriptor admitted an unbound Go value: %v", err)
			}
		})
	}
}

func publishedDeclaration(t *testing.T, local framehost.Declaration) framehost.Declaration {
	t.Helper()
	declaration, err := framehost.ParseDeclaration(local.Ref(), local.Descriptor())
	if err != nil {
		t.Fatal(err)
	}
	return declaration
}
