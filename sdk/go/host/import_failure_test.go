package host_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Tangerg/frame/sdk/go"
	framehost "github.com/Tangerg/frame/sdk/go/host"
)

func TestPlanImportFailureKeepsOriginalCandidates(t *testing.T) {
	ctx := testContext(t)
	host := testHost(t, framehost.Config{})
	service, err := framehost.NewContract[string]("example.import-diagnostic", "1")
	if err != nil {
		t.Fatal(err)
	}
	if err := host.Register(service); err != nil {
		t.Fatal(err)
	}
	var setups atomic.Int64
	setup := func(context.Context, framehost.Setup) ([]framehost.ExportValue, error) {
		setups.Add(1)
		return []framehost.ExportValue{framehost.Export("value", service).Value("value")}, nil
	}
	providers := make([]framehost.ExportRef, 0, 2)
	for _, id := range []string{"first", "second"} {
		plugin := installNative(t, host, id, framehost.Unit{
			Declaration: framehost.UnitDeclaration{ID: "provider", Profile: framehost.NativeGo, Exports: []framehost.ExportDeclaration{{Name: "value", Contract: service.Ref()}}},
			Setup:       setup,
		})
		providers = append(providers, source(id, plugin, "provider", "value", service.Ref()))
	}
	required := framehost.ImportRequirement{Slot: "formatter", Contract: service.Ref()}
	consumer := installNative(t, host, "consumer", framehost.Unit{
		Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo, Imports: framehost.DeclareImports([]framehost.ImportRequirement{required})},
		Setup:       setup,
	})
	root := framehost.UnitRef{InstallationID: "consumer", Release: consumer.Revision(), UnitID: "main"}
	_, failure := host.PlanUnit(ctx, "", root, nil)
	var detail framehost.ImportFailure
	if !errors.Is(failure, framehost.ErrAmbiguous) || !errors.As(failure, &detail) {
		t.Fatalf("ambiguous plan did not expose its original import: %v", failure)
	}
	if detail.Consumer() != root || detail.Import() != required || !slices.Equal(detail.Providers(), providers) {
		t.Fatalf("wrong captured import: %s, %+v, %+v", detail.Consumer(), detail.Import(), detail.Providers())
	}
	if !strings.Contains(failure.Error(), root.String()) || !strings.Contains(failure.Error(), required.Slot) {
		t.Fatalf("human diagnostic lost consumer or slot: %v", failure)
	}
	encoded, err := json.Marshal(detail)
	if err != nil {
		t.Fatal(err)
	}
	var projection struct {
		Consumer  framehost.UnitRef           `json:"consumer"`
		Import    framehost.ImportRequirement `json:"import"`
		Providers []framehost.ExportRef       `json:"providers"`
	}
	if err := json.Unmarshal(encoded, &projection); err != nil {
		t.Fatal(err)
	}
	if projection.Consumer != root || projection.Import != required || !slices.Equal(projection.Providers, providers) {
		t.Fatalf("json lost original import facts: %s", encoded)
	}
	returned := detail.Providers()
	returned[0] = framehost.ExportRef{}
	detail = framehost.ImportFailure{}
	if err := host.Disable(ctx, "first"); err != nil {
		t.Fatal(err)
	}
	if _, err := host.PlanUnit(ctx, "", root, nil); err != nil {
		t.Fatalf("remaining provider did not resolve a fresh plan: %v", err)
	}
	if !errors.As(failure, &detail) {
		t.Fatal("replacing the read handle changed the original failure")
	}
	retained, err := json.Marshal(detail)
	if err != nil || string(retained) != string(encoded) {
		t.Fatalf("later selection or caller mutation rewrote the failure: %s, %v", retained, err)
	}
	if setups.Load() != 0 || len(host.Observations()) != 0 {
		t.Fatal("explaining a plan started plugin code")
	}
}

func TestPlanImportFailureDistinguishesExplicitCardinalityFromCollections(t *testing.T) {
	ctx := testContext(t)
	host := testHost(t, framehost.Config{})
	service, err := framehost.NewContract[string]("example.selected-service", "1")
	if err != nil {
		t.Fatal(err)
	}
	point, err := framehost.NewPoint[string, string]("example.selected-point", "1")
	if err != nil {
		t.Fatal(err)
	}
	if err := host.Register(service, point); err != nil {
		t.Fatal(err)
	}
	setup := func(context.Context, framehost.Setup) ([]framehost.ExportValue, error) {
		t.Fatal("planning executed plugin code")
		return nil, nil
	}
	var services, contributions []framehost.ExportRef
	for _, id := range []string{"first", "second"} {
		plugin := installNative(t, host, id, framehost.Unit{
			Declaration: framehost.UnitDeclaration{ID: "provider", Profile: framehost.NativeGo, Exports: []framehost.ExportDeclaration{
				{Name: "service", Contract: service.Ref()},
				{Name: "contribution", Contract: point.Ref()},
			}},
			Setup: setup,
		})
		services = append(services, source(id, plugin, "provider", "service", service.Ref()))
		contributions = append(contributions, source(id, plugin, "provider", "contribution", point.Ref()))
	}
	consumer := installNative(t, host, "consumer",
		framehost.Unit{Declaration: framehost.UnitDeclaration{ID: "single", Profile: framehost.NativeGo, Imports: []framehost.ImportDeclaration{{Slot: "input", Contract: service.Ref()}}}, Setup: setup},
		framehost.Unit{Declaration: framehost.UnitDeclaration{ID: "collection", Profile: framehost.NativeGo, Imports: []framehost.ImportDeclaration{{Slot: "input", Contract: point.Ref()}}}, Setup: setup},
	)
	single := framehost.UnitRef{InstallationID: "consumer", Release: consumer.Revision(), UnitID: "single"}
	choices := []framehost.BindingChoice{{Unit: single, Slot: "input", Providers: slices.Clone(services)}}
	_, failure := host.PlanUnit(ctx, "", single, choices)
	var detail framehost.ImportFailure
	if !errors.Is(failure, frame.ErrInvalid) || errors.Is(failure, framehost.ErrAmbiguous) || !errors.As(failure, &detail) {
		t.Fatalf("explicit service cardinality was misclassified: %v", failure)
	}
	choices[0].Providers[0] = framehost.ExportRef{}
	if detail.Consumer() != single || !slices.Equal(detail.Providers(), services) {
		t.Fatalf("explicit refusal did not capture its original choice: %+v", detail.Providers())
	}
	choices[0].Providers = nil
	_, failure = host.PlanUnit(ctx, "", single, choices)
	if !errors.Is(failure, framehost.ErrUnavailable) || !errors.As(failure, &detail) || len(detail.Providers()) != 0 {
		t.Fatalf("explicit required absence lost its refusal: %v", failure)
	}
	collection := framehost.UnitRef{InstallationID: "consumer", Release: consumer.Revision(), UnitID: "collection"}
	for _, chosen := range [][]framehost.ExportRef{nil, {contributions[1], contributions[0]}} {
		var choices []framehost.BindingChoice
		want := contributions
		if chosen != nil {
			choices = []framehost.BindingChoice{{Unit: collection, Slot: "input", Providers: chosen}}
			want = chosen
		}
		plan, err := host.PlanUnit(ctx, "", collection, choices)
		if err != nil {
			t.Fatalf("point collection was rejected as an ambiguous service: %v", err)
		}
		binding, err := plan.Snapshot()
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, unit := range binding.Units {
			if unit.Source == collection {
				found = true
				if len(unit.Imports) != 1 || !slices.Equal(unit.Imports[0].Providers, want) {
					t.Fatalf("collection lost the accepted provider order: %+v", unit.Imports)
				}
			}
		}
		if !found {
			t.Fatal("plan lost its collection consumer")
		}
	}
}
