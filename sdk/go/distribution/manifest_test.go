package distribution

import (
	json "encoding/json/v2"
	"errors"
	"testing"

	"github.com/Tangerg/frame/sdk/go"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	"github.com/Tangerg/frame/sdk/go/value"
)

func TestContractRoleIsPartOfNominalIdentity(t *testing.T) {
	service := framehost.ContractRef{Name: "example/report", Version: "1", Digest: value.Hash([]byte("service")), Kind: framehost.ServiceKind, Mode: framehost.PortableMode}
	point := service
	point.Kind, point.Digest = framehost.PointKind, value.Hash([]byte("point"))
	metadata, err := value.EncodeJSON("report")
	if err != nil {
		t.Fatal(err)
	}
	manifest := Manifest{Package: "example.report", Version: "1", AdditionalContracts: []framehost.ContractRef{service},
		Units: []Unit{{ID: "report", Profile: framehost.NativeGo, Exports: []Export{{
			ExportDeclaration: framehost.ExportDeclaration{Name: "report", Contract: point}, Metadata: metadata,
		}}}},
	}
	if err := manifest.Validate(); err != nil {
		t.Fatalf("service and consuming point cannot share their nominal name: %v", err)
	}
	changed := service
	changed.Digest = value.Hash([]byte("changed service"))
	manifest.AdditionalContracts = nil
	manifest.Units[0].Imports = []framehost.ImportRequirement{{Slot: "reader", Contract: service}}
	manifest.Units = append(manifest.Units, Unit{ID: "provider", Profile: framehost.NativeGo,
		Exports: []Export{{ExportDeclaration: framehost.ExportDeclaration{Name: "read", Contract: service}}},
	})
	if err := manifest.Validate(); err != nil {
		t.Fatalf("the same service may appear in several units: %v", err)
	}
	manifest.Units[1].Exports[0].Contract = changed
	if err := manifest.Validate(); !errors.Is(err, frame.ErrInvalid) {
		t.Fatalf("one nominal service version admitted two descriptors: %v", err)
	}
	manifest.Units[1].Exports[0].Contract = service
	manifest.AdditionalContracts = []framehost.ContractRef{point}
	if err := manifest.Validate(); !errors.Is(err, frame.ErrInvalid) {
		t.Fatalf("a unit contract was also admitted as additional: %v", err)
	}
	manifest.AdditionalContracts = nil
	manifest.Units[0].Exports[0].Contract = service
	if err := manifest.Validate(); !errors.Is(err, frame.ErrInvalid) {
		t.Fatalf("a service export was relabeled as a point contribution: %v", err)
	}
}

func TestExplicitNullPointMetadataSurvivesAuthorEncoding(t *testing.T) {
	point := framehost.ContractRef{Name: "example/actions", Version: "1", Digest: value.Hash([]byte("point")), Kind: framehost.PointKind, Mode: framehost.PortableMode}
	metadata, err := value.ParseJSON([]byte(value.Null))
	if err != nil {
		t.Fatal(err)
	}
	manifest := Manifest{Package: "example.actions", Version: "1", Artifacts: []Artifact{},
		Units: []Unit{{ID: "actions", Profile: framehost.NativeGo, Exports: []Export{{
			ExportDeclaration: framehost.ExportDeclaration{Name: "action", Contract: point}, Metadata: metadata,
		}}}},
	}
	original, err := manifest.Identity()
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := parseRelease(encoded)
	if err != nil {
		t.Fatal(err)
	}
	actual, err := decoded.Manifest.Identity()
	if err != nil || original != actual || decoded.Manifest.Units[0].Exports[0].Metadata != metadata {
		t.Fatalf("the author writer changed explicit null to omission: %s, %v", encoded, err)
	}
	manifest.Units[0].Exports[0].Metadata = value.JSON{}
	omitted, err := manifest.Identity()
	if err != nil || original == omitted {
		t.Fatalf("omitted and explicit null metadata must identify distinct releases: %v", err)
	}
}

func TestManifestParsingValidatesItsArtifactAndContractInventory(t *testing.T) {
	digest := value.Hash([]byte("artifact"))
	contract, err := framehost.NewContract[string]("inventory.contract", "1")
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name      string
		artifacts []Artifact
		contracts []framehost.ContractRef
	}{
		{name: "escaping path", artifacts: []Artifact{{Path: "../escape", Digest: digest}}},
		{name: "negative size", artifacts: []Artifact{{Path: "asset.txt", Digest: digest, Size: -1}}},
		{name: "duplicate path", artifacts: []Artifact{{Path: "asset.txt", Digest: digest}, {Path: "asset.txt", Digest: digest}}},
		{name: "incomplete contract", contracts: []framehost.ContractRef{{Name: "incomplete"}}},
		{name: "duplicate contract", contracts: []framehost.ContractRef{contract.Ref(), contract.Ref()}},
	} {
		t.Run(test.name, func(t *testing.T) {
			manifest := Manifest{Package: "inventory.package", Version: "1", Artifacts: test.artifacts, AdditionalContracts: test.contracts, Units: []Unit{}}
			if manifest.Artifacts == nil {
				manifest.Artifacts = []Artifact{}
			}
			encoded, err := json.Marshal(manifest)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := parseRelease(encoded); !errors.Is(err, frame.ErrInvalid) {
				t.Fatalf("invalid inventory was admitted: %v", err)
			}
		})
	}
}

func TestManifestFindsUnitsAndArtifactsByIdentity(t *testing.T) {
	manifest := Manifest{
		Artifacts: []Artifact{{Path: "bin/tool", Executable: true}},
		Units:     []Unit{{ID: "main"}},
	}
	if unit, found := manifest.Unit("main"); !found || unit.ID != "main" {
		t.Fatalf("declared unit was not found: %+v", unit)
	}
	if artifact, found := manifest.Artifact("bin/tool"); !found || !artifact.Executable {
		t.Fatalf("declared artifact was not found: %+v", artifact)
	}
	if _, found := manifest.Unit("other"); found {
		t.Fatal("undeclared unit was found")
	}
	if _, found := manifest.Artifact("bin/other"); found {
		t.Fatal("undeclared artifact was found")
	}
}
