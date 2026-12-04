package host_test

import (
	json "encoding/json/v2"
	"errors"
	"testing"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	"github.com/Tangerg/frame/sdk/go/value"
)

func TestKnownCapabilityIsAdmittedBeforeBindingOrRegistration(t *testing.T) {
	method, err := frame.NewMethod[string, string](frame.MethodConfig{Name: "read", Kind: frame.Query})
	testcheck.NoError(t, err)
	capability, err := frame.NewCapability("test.admitted", method.Descriptor())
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
			if _, err := framehost.BindContract[any](ref, sample.descriptor); !errors.Is(err, frame.ErrContractMismatch) {
				t.Errorf("binding accepted an invalid capability: %v", err)
			}
			if _, err := framehost.ParseDeclaration(ref, sample.descriptor); !errors.Is(err, frame.ErrContractMismatch) {
				t.Errorf("registration accepted an invalid capability: %v", err)
			}
		})
	}
}

func TestRegistryRetainsOriginalCapabilityAcrossRegistrationAndHandleReplacement(t *testing.T) {
	method, err := frame.NewMethod[string, string](frame.MethodConfig{Name: "read", Kind: frame.Query, Description: "Publisher documentation."})
	testcheck.NoError(t, err)
	original, err := frame.NewCapability("test.retained", method.Descriptor())
	testcheck.NoError(t, err)
	replacement, err := frame.NewCapability("test.replacement", method.Descriptor())
	testcheck.NoError(t, err)
	identity := original.Identity()
	for _, construction := range []string{"model", "descriptor"} {
		t.Run(construction, func(t *testing.T) {
			model := new(*original)
			contract, err := framehost.NewPortableContract[frame.Service]("1", model)
			testcheck.NoError(t, err)
			if construction == "descriptor" {
				descriptor := contract.Descriptor()
				contract, err = framehost.BindContract[frame.Service](contract.Ref(), descriptor)
				testcheck.NoError(t, err)
				descriptor[0] = '!'
			}
			*model = *replacement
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
					*view = *replacement
					retained, err := host.Capability(ref)
					if err != nil || retained.Identity() != identity {
						t.Fatalf("read handle replaced the registered identity: %v", err)
					}
					read, ok := retained.Method(method.Name())
					if !ok || read.Identity() != method.Identity() {
						t.Fatal("read handle replaced the registered method")
					}
					if read.Descriptor().Description != "" {
						t.Fatal("registered identity acquired publisher-only documentation")
					}
				}
			}
			if original.Descriptor().Methods[0].Description != method.Descriptor().Description {
				t.Fatal("registration changed the publisher's documentation")
			}
		})
	}
}

func TestForeignDescriptorCannotAcquireFrameCapabilitySemantics(t *testing.T) {
	descriptor := []byte(`{"protocol":"example","methods":["read"]}`)
	contract, err := framehost.NewDescriptorContract[string]("example.foreign", "1", descriptor)
	testcheck.NoError(t, err)
	host := testHost(t, framehost.Config{})
	testcheck.NoError(t, host.Register(contract))
	if _, err := host.Capability(contract.Ref()); !errors.Is(err, frame.ErrContractMismatch) {
		t.Fatalf("foreign descriptor acquired Frame semantics: %v", err)
	}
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
