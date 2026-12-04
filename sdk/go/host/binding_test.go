package host_test

import (
	"bytes"
	"context"
	json "encoding/json/v2"
	"errors"
	"testing"

	"github.com/Tangerg/frame/sdk/go"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	"github.com/Tangerg/frame/sdk/go/value"
)

func TestDefinitionValidatesExplicitProviders(t *testing.T) {
	service, _ := framehost.NewContract[string]("example.explicit", "1")
	point, _ := framehost.NewPoint[string, string]("example.explicit.point", "1")
	provider := framehost.ExportRef{InstallationID: "provider", Release: value.Hash([]byte("provider")), UnitID: "main", Export: "value", Contract: service.Ref()}
	other := provider
	other.Export = "other"
	member := provider
	member.Contract = point.Ref()
	otherMember := member
	otherMember.Export = "other"
	for _, test := range []struct {
		name     string
		contract framehost.ContractRef
		optional bool
		fixed    []framehost.ExportRef
		valid    bool
	}{
		{name: "unresolved", contract: service.Ref(), valid: true},
		{name: "required empty", contract: service.Ref(), fixed: []framehost.ExportRef{}},
		{name: "optional empty", contract: service.Ref(), optional: true, fixed: []framehost.ExportRef{}, valid: true},
		{name: "service", contract: service.Ref(), fixed: []framehost.ExportRef{provider}, valid: true},
		{name: "service multiple", contract: service.Ref(), fixed: []framehost.ExportRef{provider, other}},
		{name: "service duplicate", contract: service.Ref(), fixed: []framehost.ExportRef{provider, provider}},
		{name: "point duplicate", contract: point.Ref(), fixed: []framehost.ExportRef{member, member}},
		{name: "point multiple", contract: point.Ref(), fixed: []framehost.ExportRef{member, otherMember}, valid: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			plugin, err := framehost.Define(framehost.Definition{
				Revision: value.Hash([]byte(test.name)),
				Units: []framehost.Unit{{
					Declaration: framehost.UnitDeclaration{ID: "consumer", Profile: framehost.NativeGo, Imports: []framehost.ImportDeclaration{{Slot: "input", Contract: test.contract, Optional: test.optional, Fixed: test.fixed}}},
					Setup: func(context.Context, framehost.Setup) ([]framehost.ExportValue, error) {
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
	contract, err := framehost.NewContract[string]("example.file", "1")
	if err != nil {
		t.Fatal(err)
	}
	provider := framehost.ExportRef{InstallationID: "provider", Release: value.Hash([]byte("release")), UnitID: "main", Export: "read", Contract: contract.Ref()}
	unit := framehost.UnitDeclaration{ID: "worker", Profile: framehost.NativeGo, Imports: []framehost.ImportDeclaration{
		{Slot: "auto", Contract: contract.Ref(), Optional: true},
		{Slot: "absent", Contract: contract.Ref(), Optional: true, Fixed: []framehost.ExportRef{}},
		{Slot: "file", Contract: contract.Ref(), Fixed: []framehost.ExportRef{provider}},
	}}
	copy := unit.Clone()
	copy.Imports[2].Fixed[0].Export = "other"
	wire, err := json.Marshal(unit)
	if err != nil {
		t.Fatal(err)
	}
	var decoded framehost.UnitDeclaration
	if err := value.DecodeValue(wire, &decoded, "unit"); err != nil {
		t.Fatal(err)
	}
	if err := decoded.Validate(); err != nil {
		t.Fatal(err)
	}
	if decoded.Imports[0].Fixed != nil || decoded.Imports[1].Fixed == nil || len(decoded.Imports[1].Fixed) != 0 || len(decoded.Imports[2].Fixed) != 1 || decoded.Imports[2].Fixed[0] != provider {
		t.Fatalf("unit lost its original import wiring: %s", wire)
	}
	pinned, err := json.Marshal(decoded.Imports[1])
	if err != nil {
		t.Fatal(err)
	}
	var portable framehost.ImportRequirement
	if err := value.DecodeValue(pinned, &portable, "package import"); err == nil {
		t.Fatalf("package import accepted Host wiring: %s", pinned)
	}
	ref := framehost.UnitRef{InstallationID: "consumer", Release: provider.Release, UnitID: unit.ID}
	record := framehost.BindingSnapshot{UnitRoots: []framehost.UnitRef{ref}, Units: []framehost.UnitBinding{{Source: ref, Configuration: value.Hash([]byte("{}")), Imports: []framehost.ImportBinding{{ImportRequirement: decoded.Imports[1].ImportRequirement, Providers: []framehost.ExportRef{}}}}}}
	retained, err := record.Canonical()
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(retained.Bytes(), []byte(`"fixed"`)) {
		t.Fatalf("retained setup leaked declaration wiring: %s", retained.String())
	}
	if _, err := framehost.ParseBinding(retained.Bytes()); err != nil {
		t.Fatal(err)
	}
}
