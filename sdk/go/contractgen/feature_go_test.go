package contractgen

import (
	"encoding/json"
	"go/ast"
	"go/constant"
	"go/parser"
	"go/token"
	"go/types"
	"slices"
	"testing"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go"
)

func TestGoStringEnumsOnlyPublishAdmittedStringLiterals(t *testing.T) {
	for _, test := range []struct {
		name   string
		schema string
		values []string
	}{
		{name: "mixed literals", schema: `{"type":"string","enum":[null,true,42,{},[],"approved"]}`, values: []string{"approved"}},
		{name: "empty string", schema: `{"type":"string","enum":[null,"","approved"]}`, values: []string{"", "approved"}},
		{name: "composed enum", schema: `{"type":"string","allOf":[{"enum":[null,"approved"]}]}`, values: []string{"approved"}},
		{name: "pattern narrows enum", schema: `{"type":"string","enum":["approved","denied"],"pattern":"^approved$"}`, values: []string{"approved"}},
		{name: "union narrows enum", schema: `{"type":"string","enum":["approved","denied"],"anyOf":[{"const":"approved"},{"const":"pending"}]}`, values: []string{"approved"}},
		{name: "exclusive union narrows enum", schema: `{"type":"string","enum":["approved","denied"],"oneOf":[{"enum":["approved","denied"]},{"const":"denied"}]}`, values: []string{"approved"}},
		{name: "reference narrows enum", schema: `{"$defs":{"Decision":{"type":"string","enum":["approved"]}},"type":"string","enum":["approved","denied"],"$ref":"#/$defs/Decision"}`, values: []string{"approved"}},
		{name: "negation narrows enum", schema: `{"type":"string","enum":["approved","denied"],"not":{"const":"denied"}}`, values: []string{"approved"}},
		{name: "conditional narrows enum", schema: `{"type":"string","enum":["approved","denied"],"if":{"const":"denied"},"then":false}`, values: []string{"approved"}},
		{name: "format narrows enum", schema: `{"type":"string","enum":["2026-11-12","invalid"],"format":"date"}`, values: []string{"2026-11-12"}},
		{name: "null constant", schema: `{"type":"string","const":null}`},
		{name: "string constant", schema: `{"type":"string","const":"approved"}`, values: []string{"approved"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			descriptor := frame.MethodDescriptor{
				Name: "acme/read", Kind: frame.Query, Target: "installation", Description: "Read a review.",
				Input: []byte(`{"type":"boolean"}`), Output: []byte(test.schema),
			}
			method, err := frame.AdmitMethod(descriptor)
			testcheck.NoError(t, err)
			data, err := featureDescriptor(method.Descriptor())
			testcheck.NoError(t, err)
			feature, err := buildFeature(data, nil)
			testcheck.NoError(t, err)
			projection, err := feature.goProjection(GoOutput{Package: "consumer"})
			testcheck.NoError(t, err)
			files := token.NewFileSet()
			file, err := parser.ParseFile(files, "contract.go", projection, parser.AllErrors)
			testcheck.NoError(t, err)
			compiled, err := (&types.Config{}).Check("consumer", files, []*ast.File{file}, nil)
			if err != nil {
				t.Fatalf("generated enum does not compile: %v\n%s", err, projection)
			}
			output := compiled.Scope().Lookup("ReadOutput")
			if output == nil {
				t.Fatal("generated contract omitted its output type")
			}
			var values []string
			for _, name := range compiled.Scope().Names() {
				member, ok := compiled.Scope().Lookup(name).(*types.Const)
				if !ok || !types.Identical(member.Type(), output.Type()) {
					continue
				}
				value := constant.StringVal(member.Val())
				encoded, err := json.Marshal(value)
				testcheck.NoError(t, err)
				if err := method.ValidateOutput(encoded); err != nil {
					t.Fatalf("generated member %s=%q violates its original contract: %v", name, value, err)
				}
				values = append(values, value)
			}
			slices.Sort(values)
			if !slices.Equal(values, test.values) {
				t.Fatalf("published values=%q, want %q", values, test.values)
			}
		})
	}
}
