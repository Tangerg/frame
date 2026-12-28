package frame_test

import (
	"context"
	"testing"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

func TestPluginOwnsTheDefinitionAcrossInspections(t *testing.T) {
	contract, err := frame.NewContract[string]("text", "1")
	testcheck.NoError(t, err)
	input := frame.Optional("previous", contract).Declaration()
	input.Fixed = []frame.ExportRef{}
	output := frame.Export("text", contract)
	units := []frame.Unit{{
		Declaration: frame.UnitDeclaration{
			ID: "reader", Profile: frame.NativeGo, Imports: []frame.ImportDeclaration{input},
			Exports: []frame.ExportDeclaration{output.Declaration()},
		},
		Setup: func(context.Context, frame.Setup) ([]frame.ExportValue, error) {
			return []frame.ExportValue{output.Value("original")}, nil
		},
	}}
	plugin, err := frame.Define(frame.Definition{Revision: framevalue.Hash([]byte("original")), Units: units})
	testcheck.NoError(t, err)
	for _, snapshot := range [][]frame.Unit{units, plugin.Units()} {
		snapshot[0].Declaration.Imports[0].Fixed = nil
		snapshot[0].Declaration.Exports[0].Name = "replacement"
		snapshot[0].Setup = nil
	}
	unit := plugin.Units()[0]
	if unit.Setup == nil || unit.Declaration.Imports[0].Fixed == nil || unit.Declaration.Exports[0] != output.Declaration() {
		t.Fatalf("caller changed the captured release: %+v", unit.Declaration)
	}
}

func TestInspectContractCannotReplaceThePointSchema(t *testing.T) {
	contract, err := frame.NewDescriptorContract[string]("text", "1", []byte(`{"type":"string"}`))
	testcheck.NoError(t, err)
	point, err := frame.NewPortablePoint[string]("texts", "1", []byte(`{"type":"string"}`), contract)
	testcheck.NoError(t, err)
	view, err := frame.InspectContract(point)
	testcheck.NoError(t, err)
	replacement, err := framevalue.AdmitSchema([]byte("false"))
	testcheck.NoError(t, err)
	*view.MetadataSchema = replacement
	original, err := frame.InspectContract(point)
	testcheck.NoError(t, err)
	testcheck.NoError(t, original.MetadataSchema.Validate([]byte(`"text"`)))
	testcheck.Equal(t, original.ValueContract, contract.Ref(), "lost the member contract")
}
