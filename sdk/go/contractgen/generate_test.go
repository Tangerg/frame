package contractgen

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"go/ast"
	"go/constant"
	"go/parser"
	"go/token"
	"go/types"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/internal/tsliteral"
	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
	"github.com/Tangerg/scope/jsonschema"
)

func TestGenerateAdmitsTheCompleteSourceBeforeCallingItsDecoder(t *testing.T) {
	method, err := frame.NewMethod[string, string](frame.MethodConfig{Name: "read", Kind: frame.Query})
	testcheck.NoError(t, err)
	descriptor, err := featureDescriptor(method.Descriptor())
	testcheck.NoError(t, err)
	maximum := framevalue.PortableLimits().MaxDescriptorBytes
	atLimit := append(descriptor, bytes.Repeat([]byte(" "), maximum-len(descriptor))...)
	for _, excess := range []int{0, 2} {
		path := filepath.Join(t.TempDir(), "source.json")
		data := append(bytes.Clone(atLimit), bytes.Repeat([]byte(" "), excess)...)
		testcheck.NoError(t, os.WriteFile(path, data, 0600))
		decoded := false
		err := Generate(GenerateConfig{Source: path, Decode: func(input []byte) (Publication, error) {
			decoded = true
			if !bytes.Equal(input, data) {
				t.Errorf("decoder received %d of %d source bytes", len(input), len(data))
			}
			return portablePublication(input)
		}})
		if excess == 0 {
			if err != nil || !decoded {
				t.Fatalf("descriptor at its limit: decoded=%t, err=%v", decoded, err)
			}
		} else if decoded || !errors.Is(err, frame.ErrInvalid) || !errors.Is(err, framevalue.ErrLimit) {
			t.Fatalf("over-limit descriptor: decoded=%t, err=%v", decoded, err)
		}
	}
}

func TestInvalidGoOutputPreservesEveryDestination(t *testing.T) {
	method, err := frame.NewMethod[string, string](frame.MethodConfig{Name: "read", Kind: frame.Query})
	testcheck.NoError(t, err)
	descriptor, err := featureDescriptor(method.Descriptor())
	testcheck.NoError(t, err)
	for _, output := range []GoOutput{
		{Package: "_"}, {Package: ""}, {Package: "for"}, {Package: "two words"},
		{Package: "consumer", Prefix: "private"}, {Package: "consumer", Prefix: "_"},
	} {
		t.Run(output.Package+"/"+output.Prefix, func(t *testing.T) {
			directory := t.TempDir()
			source := filepath.Join(directory, "source.json")
			testcheck.NoError(t, os.WriteFile(source, descriptor, 0600))
			original := []byte("original output")
			destinations := []string{"schema.json", "methods.generated.ts", "valid.go", "invalid.go"}
			for _, destination := range destinations {
				testcheck.NoError(t, os.WriteFile(filepath.Join(directory, destination), original, 0600))
			}
			output.Path = filepath.Join(directory, "invalid.go")
			err := Generate(GenerateConfig{Source: source, ArtifactDirectory: directory, TypeScriptDirectory: directory, Go: []GoOutput{{Path: filepath.Join(directory, "valid.go"), Package: "consumer"}, output}})
			testcheck.ErrorIs(t, err, frame.ErrInvalid, "invalid Go configuration")
			for _, destination := range destinations {
				retained, err := os.ReadFile(filepath.Join(directory, destination))
				if err != nil || string(retained) != string(original) {
					t.Fatalf("changed %s before output admission: %q, %v", destination, retained, err)
				}
			}
			entries, err := os.ReadDir(directory)
			if err != nil || len(entries) != len(destinations)+1 {
				t.Fatalf("published another artifact before output admission: %v, %v", entries, err)
			}
		})
	}
}

func TestFeatureConsumerGenerationAcceptsAnUndocumentedMethod(t *testing.T) {
	directory := t.TempDir()
	t.Chdir(directory)
	method, err := frame.NewMethod[struct{}, string](frame.MethodConfig{Name: "acme/read", Kind: frame.Query, Target: "installation"})
	testcheck.NoError(t, err)
	data, err := featureDescriptor(method.Descriptor())
	testcheck.NoError(t, err)
	source := filepath.Join(directory, "capability.generated.json")
	testcheck.NoError(t, os.WriteFile(source, data, 0644))
	projection := filepath.Join(directory, "consumer", "contract.generated.go")
	testcheck.NoError(t, Generate(GenerateConfig{Source: source, Go: []GoOutput{{Path: projection, Package: "consumer"}}}))
	retained, err := os.ReadFile(source)
	if err != nil || string(retained) != string(data) {
		t.Fatalf("publisher descriptor changed: %v", err)
	}
	_, err = parser.ParseFile(token.NewFileSet(), projection, nil, parser.AllErrors)
	testcheck.NoError(t, err)
	entries, err := os.ReadDir(directory)
	if err != nil || len(entries) != 2 {
		t.Fatalf("consumer generated publisher artifacts: %v, %v", entries, err)
	}
}

func TestFeatureCanonicalDescriptorCanGenerateConsumers(t *testing.T) {
	method, err := frame.NewMethod[struct{}, string](frame.MethodConfig{Name: "acme/read", Kind: frame.Query, Description: "Read the retained value."})
	testcheck.NoError(t, err)
	data, err := featureDescriptor(method.Descriptor())
	testcheck.NoError(t, err)
	capability, err := frame.ParseCapability(data)
	testcheck.NoError(t, err)
	canonical := capability.Identity().Bytes()
	_, err = frame.ParseCapability(canonical)
	testcheck.NoError(t, err)
	directory := t.TempDir()
	source := filepath.Join(directory, "capability.json")
	testcheck.NoError(t, os.WriteFile(source, canonical, 0600))
	testcheck.NoError(t, Generate(GenerateConfig{Source: source, TypeScriptDirectory: directory, Go: []GoOutput{{Path: filepath.Join(directory, "types.go"), Package: "consumer"}}}))
}

func TestFeatureGenerationCannotOverwriteDescriptorSource(t *testing.T) {
	for _, name := range []string{"methods.generated.json", "capability.generated.json"} {
		t.Run(name, func(t *testing.T) {
			directory := t.TempDir()
			source := filepath.Join(directory, name)
			data := []byte(`{"authored":"retained"}`)
			testcheck.NoError(t, os.WriteFile(source, data, 0600))
			if err := Generate(GenerateConfig{Source: source, ArtifactDirectory: directory}); err == nil {
				t.Fatal("generator overwrote its descriptor input")
			}
			retained, err := os.ReadFile(source)
			if err != nil || string(retained) != string(data) {
				t.Fatalf("source changed: %s, %v", retained, err)
			}
		})
	}
}

func featureDescriptor(methods ...frame.MethodDescriptor) ([]byte, error) {
	return jsonv2.Marshal(frame.CapabilityDescriptor{Protocol: frame.CapabilityProtocol, Reference: "acme/reviews", Methods: methods})
}

func TestFeatureGenerationRefusesSourceHardLinkBeforeWritingAnyProjection(t *testing.T) {
	method, err := frame.NewMethod[struct{}, string](frame.MethodConfig{Name: "acme/read", Kind: frame.Query, Target: "installation", Description: "Read."})
	testcheck.NoError(t, err)
	data, err := featureDescriptor(method.Descriptor())
	testcheck.NoError(t, err)
	directory := t.TempDir()
	source := filepath.Join(directory, "source.json")
	testcheck.NoError(t, os.WriteFile(source, data, 0600))
	target := filepath.Join(directory, "aliased.go")
	testcheck.NoError(t, os.Link(source, target))
	outputs := filepath.Join(directory, "projections")
	if err := Generate(GenerateConfig{Source: source, ArtifactDirectory: outputs, Go: []GoOutput{{Path: target, Package: "consumer"}}}); err == nil {
		t.Fatal("overwrote source through hard link")
	}
	retained, err := os.ReadFile(source)
	if err != nil || string(retained) != string(data) {
		t.Fatalf("source changed: %v", err)
	}
	if _, err := os.Stat(outputs); !os.IsNotExist(err) {
		t.Fatalf("wrote outputs before admitting all targets: %v", err)
	}
}

func TestPublicationAdmitsEveryPhysicalDestinationBeforeReplacingFiles(t *testing.T) {
	directory := t.TempDir()
	first := filepath.Join(directory, "first.go")
	initial := []byte("original contents")
	testcheck.NoError(t, os.WriteFile(first, initial, 0600))
	hardlink := filepath.Join(directory, "hardlink.go")
	testcheck.NoError(t, os.Link(first, hardlink))
	alias := filepath.Join(directory, "alias")
	testcheck.NoError(t, os.Symlink(directory, alias))
	for _, outputs := range [][]artifact{
		{{first, []byte("new")}, {hardlink, []byte("different")}},
		{{filepath.Join(directory, "new", "out.go"), []byte("first")}, {filepath.Join(alias, "new", "out.go"), []byte("second")}},
		{{first, []byte("new")}, {directory, []byte("cannot replace directory")}},
		{{first, []byte("new")}, {filepath.Join(first, "child.go"), []byte("invalid descendant")}},
	} {
		if err := publishArtifacts("-", nil, outputs); err == nil {
			t.Fatal("admitted colliding or unwritable targets")
		}
		content, err := os.ReadFile(first)
		if err != nil || string(content) != string(initial) {
			t.Fatalf("altered earlier projection: %s, %v", content, err)
		}
	}
	testcheck.NoError(t, os.Remove(hardlink))
	testcheck.NoError(t, publishArtifacts("-", nil, []artifact{{first, []byte("new")}, {hardlink, []byte("separate")}}))
}

func TestCommitFailureRestoresPreviouslyPublishedProjections(t *testing.T) {
	directory := t.TempDir()
	target := filepath.Join(directory, "first.go")
	testcheck.NoError(t, os.WriteFile(target, []byte("original"), 0600))
	original, err := os.Stat(target)
	testcheck.NoError(t, err)
	stages := []stagedArtifact{{target: target, original: original}, {target: filepath.Join(directory, "second.go")}}
	for i := range stages {
		testcheck.NoError(t, stages[i].prepare([]byte("next")))
	}
	testcheck.NoError(t, os.Remove(filepath.Join(stages[1].stage, "next")))
	if err := commitArtifacts(stages); err == nil {
		t.Fatal("missing projection committed")
	}
	restored, err := os.Stat(target)
	if err != nil || !os.SameFile(original, restored) {
		t.Fatalf("lost original file on failed publication: %v", err)
	}
}

func TestGeneratedNamespacesPreserveLegalContractNames(t *testing.T) {
	definitions := map[string]jsontext.Value{
		"MethodInputs": []byte(`{"type":"string"}`), "MethodOutputs": []byte(`{"type":"string"}`),
		"MethodChunks": []byte(`{"type":"string"}`), "JSONNumber": []byte(`{"type":"string"}`),
		"METHODS": []byte(`{"type":"string"}`), "CAPABILITY": []byte(`{"type":"string"}`),
		"CAPABILITY_JSON": []byte(`{"type":"string"}`), "CapabilityJSON": []byte(`{"type":"string"}`),
		"ReadMethod": []byte(`{"type":"string"}`), "Array": []byte(`{"type":"array","items":{"type":"number"}}`),
		"Record": []byte(`{"type":"object","additionalProperties":{"type":"string"}}`),
	}
	properties := make(map[string]any, len(definitions))
	for name := range definitions {
		properties[name] = map[string]string{"$ref": RefPrefix + name}
	}
	schema, err := jsonv2.Marshal(map[string]any{"$defs": definitions, "type": "object", "properties": properties, "additionalProperties": false})
	testcheck.NoError(t, err)
	directory := t.TempDir()
	var samples []projectionSample
	for _, name := range []string{"__proto__", "constructor", "toString", "first/read", "second/read"} {
		samples = append(samples, projectionSample{name: name, schema: string(schema)})
	}
	generateConsumer(t, directory, samples)
	source := `import type {MethodInputs,MethodOutputs} from "./methods.generated.js";
const input: MethodInputs["__proto__"] = {body:{}};
const output: MethodOutputs["__proto__"] = {JSONNumber:"named",MethodInputs:"input",MethodOutputs:"output",MethodChunks:"chunk",METHODS:"methods",CAPABILITY:"identity",CAPABILITY_JSON:"wire",CapabilityJSON:"go wire",ReadMethod:"go method",Array:[1,2n],Record:{key:"value"}};
const first:MethodOutputs["first/read"]=output;
const second:MethodOutputs["second/read"]=output;
// @ts-expect-error A contract named JSONNumber remains distinct from the imported numeric representation.
const wrong: MethodOutputs["__proto__"] = {JSONNumber:42};
void [input,output,first,second,wrong];
`
	testcheck.NoError(t, os.WriteFile(filepath.Join(directory, "consumer.ts"), []byte(source), 0600))
	runTypeScriptConsumer(t, directory)
	command := exec.CommandContext(t.Context(), "go", "test", filepath.Join(directory, "types.go"))
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("generated Go namespace: %s\n%v", output, err)
	}
	module := (&url.URL{Scheme: "file", Path: filepath.Join(directory, "methods.generated.ts")}).String()
	runtime := fmt.Sprintf(`import assert from "node:assert/strict";
import {createHash} from "node:crypto";
import {METHODS,CAPABILITY,CAPABILITY_JSON} from %s;
assert.deepEqual(Object.keys(METHODS).sort(), ["__proto__","constructor","toString","first/read","second/read"].sort());
assert.equal(Object.getPrototypeOf(METHODS),Object.prototype);
for (const name of Object.keys(METHODS)) {
  assert.equal(Object.hasOwn(METHODS,name),true);
  assert.equal(METHODS[name].kind,"query");
}
assert.equal(createHash("sha256").update(CAPABILITY_JSON).digest("hex"),CAPABILITY.contract);
for(const method of JSON.parse(CAPABILITY_JSON).methods) {
  assert.equal(method.output.$defs.JSONNumber.type,"string");
  assert.equal(method.output.properties.JSONNumber.$ref,"#/$defs/JSONNumber");
}
`, tsliteral.String(module))
	command = exec.CommandContext(t.Context(), "node", "--input-type=module")
	command.Stdin = strings.NewReader(runtime)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("generated runtime dictionaries: %s\n%v", output, err)
	}
}

func TestTypeScriptNumberImportUsesProjectionSemantics(t *testing.T) {
	directory := t.TempDir()
	generateConsumer(t, directory, []projectionSample{{name: "literal", schema: `{"const":"JSONNumber"}`, wire: `"JSONNumber"`}})
	source, err := os.ReadFile(filepath.Join(directory, "methods.generated.ts"))
	testcheck.NoError(t, err)
	if strings.Contains(string(source), "import type") {
		t.Fatalf("application string literal created an import:\n%s", source)
	}
}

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
	bundle, err := jsonv2.Marshal(struct {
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
