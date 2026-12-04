package contractgen

import (
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
	"github.com/Tangerg/scope/jsonschema"
)

func TestFeatureCapabilityJSONPreservesIntegerSchemaLexemes(t *testing.T) {
	method, err := frame.NewMethod[struct{}, uint64](frame.MethodConfig{Name: "acme/count", Kind: frame.Query, Target: "installation", Description: "Read the original count."})
	testcheck.NoError(t, err)
	data, err := featureDescriptor(method.Descriptor())
	testcheck.NoError(t, err)
	artifacts, err := buildFeature(data, nil)
	testcheck.NoError(t, err)
	prefix := "export const CAPABILITY_JSON = "
	_, encoded, found := strings.Cut(artifacts.renderTypeScript(), prefix)
	if !found {
		t.Fatal("canonical capability source omitted")
	}
	encoded, _, _ = strings.Cut(encoded, ";\n")
	original, err := strconv.Unquote(encoded)
	testcheck.NoError(t, err)
	if !strings.Contains(original, "18446744073709551615") {
		t.Fatal("uint64 schema bound lost its exact lexeme")
	}
	if original != string(artifacts.publication.Identity.Bytes()) {
		t.Fatal("generated capability differs from its canonical owner encoding")
	}
	contract, err := frame.ParseCapability([]byte(original))
	if err != nil || contract.Identity() != artifacts.publication.Identity {
		t.Fatalf("generated capability source changed identity: %v", err)
	}
}

type featureStatus string

func (featureStatus) JSONSchemaEnum() []string { return []string{"open", "resolved"} }

type featureInput struct {
	Status   featureStatus `json:"status"`
	Revision int64         `json:"revision"`
}
type featureOutput struct {
	Accepted bool `json:"accepted"`
}

type featurePage[T any] struct {
	Rows []T `json:"rows"`
}

func TestFeatureGenerationPreservesGenericOwnerReferences(t *testing.T) {
	method, err := frame.NewMethod[struct{}, featurePage[featureOutput]](frame.MethodConfig{Name: "acme/read", Kind: frame.Query, Target: "installation", Description: "Read."})
	testcheck.NoError(t, err)
	data, err := featureDescriptor(method.Descriptor())
	testcheck.NoError(t, err)
	if _, err := buildFeature(data, nil); err != nil {
		t.Fatalf("generic owner references cannot be generated: %v", err)
	}
}

func TestFeatureGenerationReusesTheAdmittedSchemas(t *testing.T) {
	method, err := frame.NewMethod[featureInput, featureOutput](frame.MethodConfig{Name: "acme/reviews.update", Kind: frame.Command, Target: "installation", Description: "Update review."})
	testcheck.NoError(t, err)
	descriptor := method.Descriptor()
	data, err := featureDescriptor(descriptor)
	testcheck.NoError(t, err)
	generated, err := buildFeature(data, nil)
	testcheck.NoError(t, err)
	if len(generated.methods) != 1 || generated.methods[0].Name != descriptor.Name || !strings.Contains(generated.renderTypeScript(), `"open" | "resolved"`) || !strings.Contains(generated.renderTypeScript(), "revision: JSONNumber;") || !strings.Contains(generated.renderTypeScript(), "accepted: boolean;") {
		t.Fatalf("generated surface lost contract: %+v\n%s", generated.methods, generated.renderTypeScript())
	}
	contract, err := frame.ParseCapability(data)
	if err != nil || generated.publication.Identity != contract.Identity() || !strings.Contains(generated.renderTypeScript(), contract.Identity().Digest().String()) {
		t.Fatalf("generator changed canonical capability identity: %v", err)
	}
	original, err := jsonschema.Parse(descriptor.Input)
	testcheck.NoError(t, err)
	root := strings.TrimPrefix(generated.methods[0].Input, "schema.json")
	bundle, err := json.Marshal(struct {
		Schema string                    `json:"$schema"`
		Ref    string                    `json:"$ref"`
		Defs   map[string]jsontext.Value `json:"$defs"`
	}{framevalue.SchemaDialect, root, generated.definitions})
	testcheck.NoError(t, err)
	projected, err := jsonschema.Parse(bundle)
	if err != nil {
		t.Fatalf("generated Schema references are broken: %v", err)
	}
	for _, raw := range []string{`{"status":"open","revision":1}`, `{"status":"unknown","revision":1}`, `{"status":"open"}`, `{"status":"open","revision":null}`, `{"status":"open","revision":1,"extra":true}`} {
		if (original.Validate([]byte(raw)) == nil) != (projected.Validate([]byte(raw)) == nil) {
			t.Fatalf("generation changed admission for %s", raw)
		}
	}
}

func TestFeatureGenerationRefusesDuplicatesAndExternalSchemas(t *testing.T) {
	method, err := frame.NewMethod[struct{}, string](frame.MethodConfig{Name: "acme/read", Kind: frame.Query, Target: "installation", Description: "Read."})
	testcheck.NoError(t, err)
	descriptor := method.Descriptor()
	for _, descriptors := range [][]frame.MethodDescriptor{{descriptor, descriptor}, {{Name: "bad", Kind: frame.Query, Target: "installation", Description: "Read.", Input: []byte(`{"$ref":"https://example.invalid/schema"}`), Output: descriptor.Output}}} {
		data, err := featureDescriptor(descriptors...)
		testcheck.NoError(t, err)
		if _, err := buildFeature(data, nil); err == nil {
			t.Fatalf("invalid feature contract admitted: %s", data)
		}
	}
	if roots, _, err := featureNames([]frame.MethodDescriptor{{Name: "x/read.v1"}, {Name: "y/read-v1"}}); err != nil || roots["x/read.v1"] == roots["y/read-v1"] {
		t.Fatalf("distinct method identities lost their projected names: %v", err)
	}
}

func TestFeatureGoProjectionPreservesTypedFramesAndIntegerBounds(t *testing.T) {
	type Input struct {
		Limit   *int  `json:"Limit,omitzero"`
		Enabled *bool `json:"Enabled,omitzero"`
	}
	type Output struct {
		Revision uint64
		At       string `jsonschema:"format=date-time"`
		Labels   map[string]string
	}
	method, err := frame.NewMethod[Input, Output](frame.MethodConfig{Name: "acme/read.v1", Kind: frame.Query, Target: "installation", Description: "Read a typed frame."})
	testcheck.NoError(t, err)
	descriptor, err := featureDescriptor(method.Descriptor())
	testcheck.NoError(t, err)
	artifacts, err := buildFeature(descriptor, nil)
	testcheck.NoError(t, err)
	generated, err := artifacts.goProjection(GoOutput{Package: "consumer", Prefix: "Example"})
	testcheck.NoError(t, err)
	source := string(generated)
	for _, required := range []string{"Revision framevalue.Number", "At", "string", "map[string]string", "*bool", "framevalue.Number", "ExampleReadV1Method", "18446744073709551615"} {
		if !strings.Contains(source, required) {
			t.Fatalf("Go projection lost %s", required)
		}
	}
	file, err := parser.ParseFile(token.NewFileSet(), "generated.go", generated, parser.AllErrors)
	testcheck.NoError(t, err)
	ast.Inspect(file, func(node ast.Node) bool {
		if declared, ok := node.(*ast.ValueSpec); ok && len(declared.Names) == 1 && declared.Names[0].Name == "ExampleCapabilityJSON" {
			encoded, err := strconv.Unquote(declared.Values[0].(*ast.BasicLit).Value)
			testcheck.NoError(t, err)
			published, err := frame.ParseCapability([]byte(encoded))
			if err != nil || published.Identity() != artifacts.publication.Identity {
				t.Fatalf("Go projection changed the published contract: %v", err)
			}
			member, _ := published.Method(method.Name())
			if member.Descriptor().Description != method.Descriptor().Description {
				t.Fatal("Go projection discarded published method documentation")
			}
		}
		if declared, ok := node.(*ast.TypeSpec); ok && declared.Assign.IsValid() {
			t.Errorf("consumer boundary reexports an alias: %s", declared.Name.Name)
		}
		return true
	})
	scoped, err := artifacts.goProjection(GoOutput{Package: "consumer"})
	testcheck.NoError(t, err)
	for _, required := range []string{"const CapabilityJSON", "const ReadV1Method", "type Input struct", "type Output struct"} {
		if !strings.Contains(string(scoped), required) {
			t.Fatalf("package-scoped projection lost %s", required)
		}
	}
	for _, output := range []GoOutput{{Package: "consumer; bad", Prefix: "Example"}, {Package: "consumer", Prefix: "lowercase"}} {
		if _, err := artifacts.goProjection(output); err == nil {
			t.Fatal("invalid Go output configuration accepted")
		}
	}
}

func TestGeneratedConsumersRoundTripDateAndMixedObjectOutputs(t *testing.T) {
	directory := t.TempDir()
	methods := []frame.MethodDescriptor{
		{Name: "date", Kind: frame.Query, Description: "Read date.", Input: []byte(`{"type":"object"}`), Output: []byte(`{"type":"string","format":"date-time","$defs":{"pkg.":{"type":"string"},"Wrapper":{"$ref":"#/$defs/pkg."}}}`)},
		{Name: "mixed", Kind: frame.Query, Description: "Read object.", Input: []byte(`{"type":"object"}`), Output: []byte(`{"type":"object","properties":{"id":{"type":"integer"}},"required":["id"],"additionalProperties":{"type":"string"}} `)},
	}
	descriptor, err := featureDescriptor(methods...)
	testcheck.NoError(t, err)
	source := filepath.Join(directory, "source.json")
	testcheck.NoError(t, os.WriteFile(source, descriptor, 0600))
	testcheck.NoError(t, Generate(GenerateConfig{Source: source, TypeScriptDirectory: directory, Go: []GoOutput{{Path: filepath.Join(directory, "types.go"), Package: "consumer"}}}))
	ts, err := os.ReadFile(filepath.Join(directory, "methods.generated.ts"))
	if err != nil || !strings.Contains(string(ts), "{ id: JSONNumber } & Record<string, string | JSONNumber>") {
		t.Fatalf("unusable mixed object projection: %s, %v", ts, err)
	}
	test := `package consumer
import ("testing"; json "encoding/json/v2")
func TestConsumer(t *testing.T){
 for _,sample:=range []struct{wire string;value any}{
  {"\"2025-01-01T00:00:00Z\"",new(DateOutput)},
  {"{\"id\":1,\"memo\":\"ok\"}",new(MixedOutput)},
 }{
   if err:=json.Unmarshal([]byte(sample.wire),sample.value);err!=nil{t.Fatal(err)}
   got,err:=json.Marshal(sample.value,json.Deterministic(true))
   if err!=nil||string(got)!=sample.wire{t.Fatalf("%s: %s %v",sample.wire,got,err)}
 }
}
`
	testcheck.NoError(t, os.WriteFile(filepath.Join(directory, "consumer_test.go"), []byte(test), 0600))
	cmd := exec.CommandContext(t.Context(), "go", "test", filepath.Join(directory, "types.go"), filepath.Join(directory, "consumer_test.go"))
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("actual generated consumer: %s %v", output, err)
	}
}
