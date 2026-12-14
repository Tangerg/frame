package contractgen

import (
	"bytes"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

type projectionSample struct{ name, schema, wire string }

func generateConsumer(t *testing.T, directory string, samples []projectionSample) {
	t.Helper()
	var methods []frame.MethodDescriptor
	for _, sample := range samples {
		methods = append(methods, frame.MethodDescriptor{Name: sample.name, Kind: frame.Query, Description: "Read the declared value.", Input: []byte(`{"type":"object","properties":{"body":{"type":"object"}}}`), Output: []byte(sample.schema)})
	}
	capability, err := frame.AdmitCapability(frame.CapabilityDescriptor{Protocol: frame.CapabilityProtocol, Reference: "test/projection", Methods: methods})
	testcheck.NoError(t, err)
	for _, sample := range samples {
		if sample.wire == "" {
			continue
		}
		method, _ := capability.Method(sample.name)
		if err := method.ValidateOutput([]byte(sample.wire)); err != nil {
			t.Fatalf("original %s rejects sample: %v", sample.name, err)
		}
	}
	data, err := json.Marshal(capability.Descriptor())
	testcheck.NoError(t, err)
	source := filepath.Join(directory, "capability.json")
	testcheck.NoError(t, os.WriteFile(source, data, 0600))
	testcheck.NoError(t, Generate(GenerateConfig{Source: source, ArtifactDirectory: filepath.Join(directory, "schema"), TypeScriptDirectory: directory, Go: []GoOutput{{Path: filepath.Join(directory, "types.go"), Package: "consumer"}}}))
}

func TestGeneratedGoConsumersPreserveAllAdmittedValues(t *testing.T) {
	t.Parallel()
	samples := []projectionSample{
		{"number", `{"type":"number"}`, `9007199254740993`},
		{"integer", `{"type":"integer"}`, `18446744073709551616`},
		{"unsigned", `{"type":"integer","minimum":0.0,"maximum":18446744073709551615}`, `18446744073709551615`},
		{"integerExponent", `{"type":"integer","minimum":0,"maximum":10}`, `1e0`},
		{"negativeZero", `{"type":"integer","minimum":-10,"maximum":10}`, `-0`},
		{"decimal", `{"type":"number"}`, `2.50`},
		{"largeExponent", `{"type":"number"}`, `1e400`},
		{"open", `{"type":"object"}`, `{"memo":"kept"}`},
		{"mixed", `{"type":"object","properties":{"id":{"type":"string"}},"required":["id"]}`, `{"id":"id-1","memo":9007199254740993}`},
		{"nested", `{"type":"object","properties":{"number":{"type":"number"},"body":{"type":"object"},"at":{"type":"string","format":"date-time"}},"required":["number","body","at"],"additionalProperties":false}`, `{"number":2.50,"body":{"memo":"kept"},"at":"2025-01-01T00:00:00.12345678901Z"}`},
		{"nullable", `{"type":["number","null"]}`, `1e400`},
		{"nullableNull", `{"type":["number","null"]}`, `null`},
		{"nullableString", `{"type":["string","null"]}`, `"kept"`},
		{"union", `{"oneOf":[{"type":"number"},{"type":"string"}]}`, `"kept"`},
		{"nullableField", `{"type":"object","properties":{"value":{"type":["number","null"]}},"additionalProperties":false}`, `{"value":null}`},
		{"nullableReferenceField", `{"type":"object","properties":{"value":{"$ref":"#/$defs/Nullable"}},"additionalProperties":false,"$defs":{"Nullable":{"type":["number","null"]}}}`, `{"value":null}`},
		{"opaqueField", `{"type":"object","properties":{"value":{}},"additionalProperties":false}`, `{"value":null}`},
		{"nullField", `{"type":"object","properties":{"value":{"type":"null"}},"additionalProperties":false}`, `{"value":null}`},
		{"absentNullableField", `{"type":"object","properties":{"value":{"type":["number","null"]}},"additionalProperties":false}`, `{}`},
		{"anyValue", `true`, `{"value":null}`},
		{"memberNames", `{"type":"object","properties":{"":{"type":"number"},"-":{"type":"number"},"a,b":{"type":"number"},"a'b":{"type":"number"},"a\"b":{"type":"number"}},"additionalProperties":false}`, `{"":1,"-":2,"a,b":3,"a'b":4,"a\"b":5}`},
		{"unicodeName", `{"type":"object","properties":{"世界":{"type":"string"}},"additionalProperties":false}`, `{"世界":"kept"}`},
		{"date", `{"type":"string","format":"date-time","$defs":{"pkg.":{"type":"string"},"Wrapper":{"$ref":"#/$defs/pkg."}}}`, `"2025-01-01T00:00:00Z"`},
		{"typedAdditional", `{"type":"object","properties":{"id":{"type":"integer"}},"required":["id"],"additionalProperties":{"type":"string"}}`, `{"id":1,"memo":"ok"}`},
	}
	directory := t.TempDir()
	generateConsumer(t, directory, samples)
	var consumer strings.Builder
	fmt.Fprintf(&consumer, "package consumer\nimport(\"testing\"; json \"encoding/json/v2\"; %q)\nfunc TestRoundTrip(t *testing.T){\n", goValuePackage)
	for _, sample := range samples {
		fmt.Fprintf(&consumer, "{ var decoded %sOutput; wire:=[]byte(%q); if err:=value.DecodeValue(wire,&decoded,\"output\");err!=nil{t.Fatal(err)}; got,err:=json.Marshal(decoded);if err!=nil{t.Fatal(err)}; before,err:=value.ParseJSON(wire);if err!=nil{t.Fatal(err)};after,err:=value.ParseJSON(got);if err!=nil{t.Fatal(err)};if before!=after{t.Fatalf(\"roundtrip changed %%s into %%s\",wire,got)} }\n", goFeatureIdentifier(sample.name), sample.wire)
	}
	consumer.WriteString("}\n")
	test := filepath.Join(directory, "consumer_test.go")
	testcheck.NoError(t, os.WriteFile(test, []byte(consumer.String()), 0600))
	command := exec.CommandContext(t.Context(), "go", "test", filepath.Join(directory, "types.go"), test)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("generated consumer: %s\n%v", output, err)
	}
}

func TestGeneratedTypeScriptConsumersPreserveShapeConstraints(t *testing.T) {
	t.Parallel()
	samples := []projectionSample{
		{"array", `{"type":"array","items":{"allOf":[{"type":"string"},{"const":"x"}]}}`, `["x"]`},
		{"union", `{"type":"object","properties":{"id":{"type":"string"},"kind":{"type":"string"}},"required":["id"],"oneOf":[{"properties":{"kind":{"const":"a"}},"required":["kind"]},{"properties":{"kind":{"const":"b"}},"required":["kind"]}]}`, `{"id":"id-1","kind":"a"}`},
		{"open", `{"type":"object"}`, `{"memo":"kept"}`},
		{"nested", `{"$defs":{"Problem":{"type":"object","properties":{"detail":{"type":"string"},"type":{"type":"string"}},"required":["type"],"additionalProperties":false}},"$ref":"#/$defs/Problem","allOf":[{"properties":{"type":{"const":"failed"}},"required":["detail"]}]}`, `{"detail":"explanation","type":"failed"}`},
		{"impossible", `{"type":"object","properties":{"id":{"type":"string"}},"required":["id"],"oneOf":[{"properties":{"id":false}}]}`, ""},
		{"contradictoryLiteral", `{"type":"string","enum":["a"],"const":"b"}`, ""},
		{"forbidden", `false`, ""},
		{"exactUnion", `{"oneOf":[{"type":"number"},{"type":"null"}]}`, `1e400`},
		{"nullableObject", `{"$defs":{"OptionalRecord":{"type":["object","null"],"properties":{"id":{"type":"string"}}}},"$ref":"#/$defs/OptionalRecord","required":["id"]}`, `null`},
		{"requiredAdditional", `{"type":"object","additionalProperties":{"type":"string"},"required":["id"]}`, `{"id":"id-1"}`},
		{"applicator", `{"properties":{"id":{"type":"string"}},"required":["id"]}`, `42`},
	}
	directory := t.TempDir()
	generateConsumer(t, directory, samples)
	source := `import type {ArrayOutput,UnionOutput,OpenOutput,OpenInput,NestedOutput,ExactUnionOutput,ImpossibleOutput,ContradictoryLiteralOutput,ForbiddenOutput,NullableObjectOutput,RequiredAdditionalOutput,ApplicatorOutput} from "./methods.generated.js";
const array: ArrayOutput = ["x"];
const union: UnionOutput = {id:"id-1",kind:"a"};
const open: OpenOutput = {memo:"kept"};
const input: OpenInput = {body:{k:1}};
const nested: NestedOutput = {detail:"explanation",type:"failed"};
const exact: ExactUnionOutput = 9007199254740993n;
// @ts-expect-error An exact numeric union still excludes strings.
const invalidNumber: ExactUnionOutput = "1e400";
const nullable: NullableObjectOutput = null;
const nullableRecord: NullableObjectOutput = {id:"id-1"};
const requiredAdditional: RequiredAdditionalOutput = {id:"id-1"};
const applicator: ApplicatorOutput = 42;
// @ts-expect-error The base required property survives each union branch.
const missingId: UnionOutput = {kind:"a"};
// @ts-expect-error An open JSON object still excludes scalar values.
const scalar: OpenOutput = 42;
// @ts-expect-error Both the referenced frame and its narrowing require their fields.
const missingDetail: NestedOutput = {type:"failed"};
// @ts-expect-error A forbidden required field makes this branch unsatisfiable.
const impossible: ImpossibleOutput = {id:"id-1"};
// @ts-expect-error A const does not replace its sibling enum constraint.
const contradictory: ContradictoryLiteralOutput = "b";
// @ts-expect-error A false schema admits no value.
const forbidden: ForbiddenOutput = null;
// @ts-expect-error A nullable reference still constrains its object members.
const missingNullableId: NullableObjectOutput = {};
// @ts-expect-error A required additional property retains its additional schema.
const invalidAdditional: RequiredAdditionalOutput = {id:42};
// @ts-expect-error Applicators without type still constrain object instances.
const missingApplicatorId: ApplicatorOutput = {};
void [array,union,open,input,nested,exact,invalidNumber,nullable,nullableRecord,requiredAdditional,applicator,missingId,scalar,missingDetail,impossible,contradictory,forbidden,missingNullableId,invalidAdditional,missingApplicatorId];
`
	testcheck.NoError(t, os.WriteFile(filepath.Join(directory, "consumer.ts"), []byte(source), 0600))
	runTypeScriptConsumer(t, directory)
}

func runTypeScriptConsumer(t *testing.T, directory string) {
	t.Helper()
	root, err := filepath.Abs("../../..")
	testcheck.NoError(t, err)
	config := struct {
		CompilerOptions map[string]any `json:"compilerOptions"`
		Files           []string       `json:"files"`
	}{
		CompilerOptions: map[string]any{"strict": true, "noEmit": true, "target": "ES2024", "module": "NodeNext", "paths": map[string][]string{"@frame/sdk/json": {filepath.Join(root, "sdk", "typescript", "src", "json.ts")}}}, Files: []string{"consumer.ts"},
	}
	data, err := json.Marshal(config)
	testcheck.NoError(t, err)
	path := filepath.Join(directory, "tsconfig.json")
	testcheck.NoError(t, os.WriteFile(path, data, 0600))
	command := exec.CommandContext(t.Context(), filepath.Join(root, "node_modules", ".bin", "tsc"), "-p", path)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("generated TypeScript consumer (run npm ci first): %s\n%v", output, err)
	}
}

func TestGenerationResolvesLocalPointersAndPreservesTheirPredicates(t *testing.T) {
	t.Parallel()
	samples := []projectionSample{
		{"escaped", `{"$defs":{"A/B~C":{"type":"string"}},"$ref":"#/$defs/A~1B~0C"}`, `"ok"`},
		{"nested", `{"$defs":{"Container":{"type":"object","properties":{"name":{"type":"string"}}}},"$ref":"#/$defs/Container/properties/name"}`, `"ok"`},
		{"property", `{"type":"object","properties":{"source":{"type":"string"},"alias":{"$ref":"#/properties/source"}},"additionalProperties":false}`, `{"source":"ok","alias":"ok"}`},
		{"legacy", `{"definitions":{"Value":{"type":"string"}},"$ref":"#/definitions/Value"}`, `"ok"`},
		{"percent", `{"$defs":{"sp ace":{"type":"string"}},"$ref":"#/$defs/sp%20ace"}`, `"ok"`},
		{"recursive", `{"type":"array","items":{"$ref":"#"}}`, `[[],[[]]]`},
		{"recursiveObject", `{"type":"object","properties":{"next":{"$ref":"#"}},"required":["next"],"additionalProperties":false}`, ""},
		{"nullableReference", `{"type":["string","null"],"$defs":{"Text":{"type":["string","null"]}},"$ref":"#/$defs/Text"}`, `"ok"`},
	}
	directory := t.TempDir()
	generateConsumer(t, directory, samples)
	data, err := os.ReadFile(filepath.Join(directory, "schema", "schema.json"))
	testcheck.NoError(t, err)
	var bundle struct {
		Defs map[string]jsontext.Value `json:"$defs"`
	}
	testcheck.NoError(t, json.Unmarshal(data, &bundle))
	for _, sample := range samples {
		raw, err := json.Marshal(struct {
			Ref  string                    `json:"$ref"`
			Defs map[string]jsontext.Value `json:"$defs"`
		}{RefPrefix + goFeatureIdentifier(sample.name) + "Output", bundle.Defs})
		testcheck.NoError(t, err)
		projected, err := framevalue.AdmitSchema(raw)
		if err != nil {
			t.Fatalf("%s projected graph: %v", sample.name, err)
		}
		original, err := framevalue.AdmitSchema([]byte(sample.schema))
		testcheck.NoError(t, err)
		for _, wire := range []string{sample.wire, `null`, `42`, `"other"`, `{}`, `[]`} {
			if (original.Validate([]byte(wire)) == nil) != (projected.Validate([]byte(wire)) == nil) {
				t.Fatalf("%s changed predicate for %s", sample.name, wire)
			}
		}
	}
	goCheck := exec.CommandContext(t.Context(), "go", "test", filepath.Join(directory, "types.go"))
	if output, err := goCheck.CombinedOutput(); err != nil {
		t.Fatalf("referenced Go consumer: %s %v", output, err)
	}
	ts := `import type * as C from "./methods.generated.js"; const recursive:C.RecursiveOutput=[[],[[]]]; const escaped:C.EscapedOutput="ok"; const nested:C.NestedOutput="ok"; const legacy:C.LegacyOutput="ok"; const nullable:C.NullableReferenceOutput=null; void [recursive,escaped,nested,legacy,nullable];`
	testcheck.NoError(t, os.WriteFile(filepath.Join(directory, "consumer.ts"), []byte(ts), 0600))
	runTypeScriptConsumer(t, directory)
}

func TestSharedDefinitionEqualityUsesCanonicalJSON(t *testing.T) {
	first := jsontext.Value(`{"$defs":{"Value":{"type":"string","minLength":1}},"$ref":"#/$defs/Value"}`)
	second := jsontext.Value(`{"$defs":{"Value":{"minLength":1,"type":"string"}},"$ref":"#/$defs/Value"}`)
	before, err := framevalue.ParseJSON(first)
	testcheck.NoError(t, err)
	after, err := framevalue.ParseJSON(second)
	if err != nil || before != after {
		t.Fatalf("bad test identities: %v", err)
	}
	directory := t.TempDir()
	generateConsumer(t, directory, []projectionSample{{"one", string(first), `"ok"`}, {"two", string(second), `"ok"`}})
	generateConsumer(t, t.TempDir(), []projectionSample{
		{"one", `{"$defs":{"Value":{"const":{"a":1,"b":2}}},"$ref":"#/$defs/Value"}`, `{"a":1,"b":2}`},
		{"two", `{"$defs":{"Value":{"const":{"b":2,"a":1}}},"$ref":"#/$defs/Value"}`, `{"a":1,"b":2}`},
	})
}

func TestExactNumberPublishesItsNumericShape(t *testing.T) {
	method, err := frame.NewMethod[struct{}, framevalue.Number](frame.MethodConfig{Name: "number", Kind: frame.Query, Description: "Read an exact number."})
	testcheck.NoError(t, err)
	for _, sample := range []string{"2.50", "1e400", "18446744073709551616"} {
		if err := method.ValidateOutput([]byte(sample)); err != nil {
			t.Fatalf("numeric shape rejects %s: %v", sample, err)
		}
	}
	testcheck.Error(t, method.ValidateOutput([]byte(`"1"`)), "numeric shape accepted a string")
}

func TestGeneratedConsumersShareAdmittedStringEnums(t *testing.T) {
	t.Parallel()
	directory := t.TempDir()
	generateConsumer(t, directory, []projectionSample{
		{name: "review", schema: `{"$defs":{"Decision":{"type":"string","enum":["approved","denied"]}},"type":"object","properties":{"state":{"type":"string","$ref":"#/$defs/Decision","pattern":"^approved$"}},"required":["state"],"additionalProperties":false}`, wire: `{"state":"approved"}`},
		{name: "other", schema: `{"$defs":{"Decision":{"type":"string","enum":["queued","done"]}},"type":"string","$ref":"#/$defs/Decision","not":{"const":"done"}}`, wire: `"queued"`},
		{name: "exclusive", schema: `{"type":"string","oneOf":[{"enum":["approved","denied"]},{"const":"denied"}]}`, wire: `"approved"`},
		{name: "impossible", schema: `{"type":"string","enum":["denied"],"not":{"const":"denied"}}`},
		{name: "open", schema: `{"type":"string","anyOf":[{"const":"approved"},{"type":"string"}]}`, wire: `"invented"`},
		{name: "colliding", schema: `{"type":"string","enum":["a-b","a_b"]}`, wire: `"a-b"`},
	})
	goConsumer := `package consumer
import (
    "testing"
    "github.com/Tangerg/frame/sdk/go"
    "github.com/Tangerg/frame/sdk/go/value"
)
var _ interface{ JSONSchemaEnum() []string } = ReviewOutputState("")
var _ interface{ JSONSchemaEnum() []string } = OtherOutput("")
func TestEnums(t *testing.T) {
    capability, err := frame.ParseCapability([]byte(CapabilityJSON))
    if err != nil { t.Fatal(err) }
    review, _ := capability.Method(ReviewMethod)
    schema, err := value.SchemaFor[ReviewOutput]()
    if err != nil { t.Fatal(err) }
    projected, err := value.AdmitSchema(schema)
    if err != nil { t.Fatal(err) }
    for _, sample := range []struct{ wire string; admitted bool }{
        {"{\"state\":\"approved\"}",true},
        {"{\"state\":\"denied\"}",false},
        {"{\"state\":\"invented\"}",false},
    } {
        decoded := ReviewOutput{State:ReviewOutputStateApproved}
        for _, admission := range []error{review.ValidateOutput([]byte(sample.wire)), projected.Validate([]byte(sample.wire)), value.DecodeValue([]byte(sample.wire),&decoded,"review")} {
            if (admission==nil)!=sample.admitted { t.Fatalf("admission of %s: %v",sample.wire,admission) }
        }
        if decoded.State!=ReviewOutputStateApproved { t.Fatal("refusal changed its destination") }
    }
    members := OtherOutput("").JSONSchemaEnum()
    if len(members)!=1 || members[0]!=string(OtherOutputQueued) { t.Fatalf("scope changed: %q",members) }
    members[0]="invented"
    if OtherOutput("").JSONSchemaEnum()[0]!=string(OtherOutputQueued) { t.Fatal("vocabulary escaped its owner") }
    if len(CollidingOutput("").JSONSchemaEnum())!=2 || CollidingOutputAB!="a-b" || CollidingOutputAB2!="a_b" { t.Fatal("colliding names changed the vocabulary") }
    var exclusive ExclusiveOutput
    if err:=value.DecodeValue([]byte("\"denied\""),&exclusive,"exclusive");err==nil { t.Fatal("overlapping oneOf branches escaped their contract") }
}
`
	test := filepath.Join(directory, "consumer_test.go")
	testcheck.NoError(t, os.WriteFile(test, []byte(goConsumer), 0600))
	command := exec.CommandContext(t.Context(), "go", "test", filepath.Join(directory, "types.go"), test)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("generated Go enum consumer: %s\n%v", output, err)
	}
	typeScriptConsumer := `import type {ReviewOutput,OtherOutput,ExclusiveOutput,ImpossibleOutput,OpenOutput} from "./methods.generated.js";
const review: ReviewOutput = {state:"approved"};
const other: OtherOutput = "queued";
const exclusive: ExclusiveOutput = "approved";
const open: OpenOutput = "invented";
// @ts-expect-error The original pattern excludes this enum member.
const invalidReview: ReviewOutput = {state:"denied"};
// @ts-expect-error The second method retains its own definition scope and negation.
const invalidOther: OtherOutput = "done";
// @ts-expect-error Matching both oneOf branches excludes this member.
const invalidExclusive: ExclusiveOutput = "denied";
// @ts-expect-error An empty vocabulary cannot admit its original candidate.
const invalidImpossible: ImpossibleOutput = "denied";
void [review,other,exclusive,open,invalidReview,invalidOther,invalidExclusive,invalidImpossible];
`
	testcheck.NoError(t, os.WriteFile(filepath.Join(directory, "consumer.ts"), []byte(typeScriptConsumer), 0600))
	runTypeScriptConsumer(t, directory)
}

func TestGeneratedNullableOutputAndChunkUseTheDeclaredCodec(t *testing.T) {
	t.Parallel()
	descriptor, err := featureDescriptor(frame.MethodDescriptor{
		Name: "read", Kind: frame.Query, Description: "Read a nullable value.",
		Input:  []byte(`{"type":"object","additionalProperties":false}`),
		Output: []byte(`{"type":["string","null"]}`),
		Stream: []byte(`{"type":["string","null"]}`),
	})
	testcheck.NoError(t, err)
	directory := t.TempDir()
	source := filepath.Join(directory, "capability.json")
	testcheck.NoError(t, os.WriteFile(source, descriptor, 0600))
	generated := filepath.Join(directory, "types.go")
	testcheck.NoError(t, Generate(GenerateConfig{Source: source, TypeScriptDirectory: directory, Go: []GoOutput{{Path: generated, Package: "consumer"}}}))
	consumer := `package consumer
import (
    "testing"
    "github.com/Tangerg/frame/sdk/go"
    "github.com/Tangerg/frame/sdk/go/value"
)
func TestNullableFrames(t *testing.T) {
    capability, err := frame.ParseCapability([]byte(CapabilityJSON))
    if err != nil { t.Fatal(err) }
    method, found := capability.Method(ReadMethod)
    if !found { t.Fatal("generated method is absent") }
    for _, wire := range []string{"null", "\"kept\""} {
        if err := method.ValidateOutput([]byte(wire)); err != nil { t.Fatal(err) }
        if err := method.ValidateChunk([]byte(wire)); err != nil { t.Fatal(err) }
        for _, destination := range []any{new(ReadOutput), new(ReadChunk)} {
            if err := value.DecodeValue([]byte(wire), destination, "result"); err != nil { t.Fatal(err) }
            encoded, err := value.EncodeJSON(destination)
            if err != nil || encoded.String() != wire { t.Fatalf("changed %s into %s: %v", wire, encoded, err) }
        }
    }
    if method.ValidateOutput([]byte("7")) == nil || method.ValidateChunk([]byte("7")) == nil {
        t.Fatal("opaque Go representation widened the canonical predicate")
    }
}
`
	test := filepath.Join(directory, "consumer_test.go")
	testcheck.NoError(t, os.WriteFile(test, []byte(consumer), 0600))
	command := exec.CommandContext(t.Context(), "go", "test", generated, test)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("generated nullable consumer: %s\n%v", output, err)
	}
	typescript := `import type {ReadOutput, ReadChunk} from "./methods.generated.js";
const output: ReadOutput = null;
const chunk: ReadChunk = null;
const present: ReadOutput = "kept";
// @ts-expect-error The descriptor excludes numeric output.
const invalidOutput: ReadOutput = 7;
// @ts-expect-error The descriptor excludes numeric chunks.
const invalidChunk: ReadChunk = 7;
void [output, chunk, present, invalidOutput, invalidChunk];
`
	testcheck.NoError(t, os.WriteFile(filepath.Join(directory, "consumer.ts"), []byte(typescript), 0600))
	runTypeScriptConsumer(t, directory)
}

func TestGeneratedConsumersPreserveIndependentSchemaScopes(t *testing.T) {
	t.Parallel()
	methods := []frame.MethodDescriptor{
		{
			Name: "first", Kind: frame.Query, Description: "Read separate method frames.",
			Input:  []byte(`{"$defs":{"domain.Item":{"type":"string"}},"$ref":"#/$defs/domain.Item"}`),
			Output: []byte(`{"$defs":{"domain.Item":{"type":"number"}},"$ref":"#/$defs/domain.Item"}`),
			Stream: []byte(`{"$defs":{"domain.Item":{"type":"boolean"}},"$ref":"#/$defs/domain.Item"}`),
		},
		{
			Name: "second", Kind: frame.Query, Description: "Read a local recursive value.",
			Input:  []byte(`{"type":"object","additionalProperties":false}`),
			Output: []byte(`{"$defs":{"domain.Item":{"type":"array","items":{"$ref":"#/$defs/domain.Item"}}},"$ref":"#/$defs/domain.Item"}`),
		},
		{
			Name: "third", Kind: frame.Query, Description: "Read a text reference.",
			Input:  []byte(`{"type":"object","additionalProperties":false}`),
			Output: []byte(`{"$defs":{"Item":{"$ref":"#/properties/value"}},"type":"object","properties":{"value":{"type":"string"},"copy":{"$ref":"#/$defs/Item"}},"required":["value","copy"],"additionalProperties":false}`),
		},
		{
			Name: "fourth", Kind: frame.Query, Description: "Read a boolean reference.",
			Input:  []byte(`{"type":"object","additionalProperties":false}`),
			Output: []byte(`{"$defs":{"Item":{"$ref":"#/properties/value"}},"type":"object","properties":{"value":{"type":"boolean"},"copy":{"$ref":"#/$defs/Item"}},"required":["value","copy"],"additionalProperties":false}`),
		},
	}
	descriptor, err := featureDescriptor(methods...)
	testcheck.NoError(t, err)
	_, err = frame.ParseCapability(descriptor)
	testcheck.ErrorIs(t, err, nil, "original descriptor")
	directory := t.TempDir()
	source := filepath.Join(directory, "source.json")
	testcheck.NoError(t, os.WriteFile(source, descriptor, 0600))
	goOutput := GoOutput{Path: filepath.Join(directory, "types.go"), Package: "consumer"}
	testcheck.ErrorIs(t, Generate(GenerateConfig{Source: source, ArtifactDirectory: directory, TypeScriptDirectory: directory, Go: []GoOutput{goOutput}}), nil, "independently admitted schema documents")
	var bundle struct {
		Defs map[string]jsontext.Value `json:"$defs"`
	}
	data, err := os.ReadFile(filepath.Join(directory, "schema.json"))
	testcheck.NoError(t, err)
	testcheck.NoError(t, json.Unmarshal(data, &bundle))
	data, err = os.ReadFile(filepath.Join(directory, "methods.generated.json"))
	testcheck.NoError(t, err)
	var projectedMethods []featureMethod
	testcheck.NoError(t, json.Unmarshal(data, &projectedMethods))
	for _, method := range methods {
		var projected featureMethod
		for _, candidate := range projectedMethods {
			if candidate.Name == method.Name {
				projected = candidate
				break
			}
		}
		for _, frame := range []struct {
			raw jsontext.Value
			ref string
		}{{method.Input, projected.Input}, {method.Output, projected.Output}, {method.Stream, projected.Stream}} {
			if len(frame.raw) == 0 {
				continue
			}
			before, err := framevalue.AdmitSchema(frame.raw)
			testcheck.NoError(t, err)
			raw, err := json.Marshal(struct {
				Defs map[string]jsontext.Value `json:"$defs"`
				Ref  string                    `json:"$ref"`
			}{bundle.Defs, strings.TrimPrefix(frame.ref, "schema.json")})
			testcheck.NoError(t, err)
			after, err := framevalue.AdmitSchema(raw)
			if err != nil {
				t.Fatalf("projected %s: %v", frame.ref, err)
			}
			for _, wire := range []string{`null`, `"text"`, `42`, `true`, `[]`, `[[],[[]]]`, `{}`, `{"value":"text","copy":"text"}`, `{"value":true,"copy":true}`, `{"value":"text","copy":true}`} {
				if (before.Validate([]byte(wire)) == nil) != (after.Validate([]byte(wire)) == nil) {
					t.Fatalf("%s changed its local reference target for %s", frame.ref, wire)
				}
			}
		}
	}
	generated := make(map[string][]byte)
	for _, name := range []string{"schema.json", "methods.generated.ts", "types.go"} {
		generated[name], err = os.ReadFile(filepath.Join(directory, name))
		testcheck.NoError(t, err)
	}
	testcheck.NoError(t, Generate(GenerateConfig{Source: source, ArtifactDirectory: directory, TypeScriptDirectory: directory, Go: []GoOutput{goOutput}}))
	for name, original := range generated {
		repeated, err := os.ReadFile(filepath.Join(directory, name))
		if err != nil || !bytes.Equal(original, repeated) {
			t.Fatalf("document naming changed on repeated generation for %s: %v", name, err)
		}
	}
	goConsumer := `package consumer
import ("testing"; json "encoding/json/v2")
func TestScopedValues(t *testing.T) {
 for _,sample:=range []struct{wire string;value any}{
  {"\"text\"",new(FirstInputDomainItem)},
  {"42",new(FirstOutputDomainItem)},
  {"true",new(FirstChunkDomainItem)},
  {"[[],[[]]]",new(SecondOutputDomainItem)},
  {"{\"copy\":\"text\",\"value\":\"text\"}",new(ThirdOutput)},
  {"{\"copy\":true,\"value\":true}",new(FourthOutput)},
 } {
  if err:=json.Unmarshal([]byte(sample.wire),sample.value);err!=nil{t.Fatal(err)}
  encoded,err:=json.Marshal(sample.value,json.Deterministic(true))
  if err!=nil||string(encoded)!=sample.wire{t.Fatalf("%s became %s: %v",sample.wire,encoded,err)}
 }
}
`
	test := filepath.Join(directory, "consumer_test.go")
	testcheck.NoError(t, os.WriteFile(test, []byte(goConsumer), 0600))
	command := exec.CommandContext(t.Context(), "go", "test", goOutput.Path, test)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("generated Go scopes: %s\n%v", output, err)
	}
	typeScriptConsumer := `import {METHODS,type MethodInputs,type MethodOutputs,type MethodChunks} from "./methods.generated.js";
const input: MethodInputs["first"] = "text";
const output: MethodOutputs["first"] = 42;
const chunk: MethodChunks["first"] = true;
const streaming: true = METHODS.first.streaming;
const recursive: MethodOutputs["second"] = [[],[[]]];
const text: MethodOutputs["third"] = {value:"text",copy:"text"};
const boolean: MethodOutputs["fourth"] = {value:true,copy:true};
// @ts-expect-error Input and output retain different local Item definitions.
const wrongInput: MethodInputs["first"] = 42;
// @ts-expect-error A chunk definition cannot replace its output definition.
const wrongOutput: MethodOutputs["first"] = true;
// @ts-expect-error Equal reference spellings resolve in their original document.
const wrongReference: MethodOutputs["fourth"] = {value:true,copy:"text"};
void [input,output,chunk,streaming,recursive,text,boolean,wrongInput,wrongOutput,wrongReference];
`
	testcheck.NoError(t, os.WriteFile(filepath.Join(directory, "consumer.ts"), []byte(typeScriptConsumer), 0600))
	runTypeScriptConsumer(t, directory)
}

func TestExpandedRootKeepsAddressedSubschemas(t *testing.T) {
	t.Parallel()
	method := frame.MethodDescriptor{
		Name: "read", Kind: frame.Query, Description: "Read the original field shape.",
		Input: []byte(`{"type":"boolean"}`),
		Output: []byte(`{
			"$defs":{"example.Record":{
				"type":"object",
				"properties":{"value":{"type":"string","enum":["kept","refused"],"pattern":"^kept$"},"copy":{"$ref":"#/properties/value"}},
				"required":["value","copy"],"additionalProperties":false
			},"example.Mirror":{"$ref":"#/properties/value"}},
			"type":"object",
			"properties":{"value":{"type":"string","enum":["kept","refused"],"pattern":"^kept$"},"copy":{"$ref":"#/properties/value"}},
			"required":["value","copy"],"additionalProperties":false
		}`),
	}
	data, err := featureDescriptor(method)
	testcheck.NoError(t, err)
	_, err = frame.ParseCapability(data)
	testcheck.ErrorIs(t, err, nil, "original contract")
	feature, err := buildFeature(data, nil)
	testcheck.ErrorIs(t, err, nil, "root projection lost an addressed subschema")
	projectedJSON, err := json.Marshal(struct {
		Ref  string                    `json:"$ref"`
		Defs map[string]jsontext.Value `json:"$defs"`
	}{RefPrefix + "ReadOutput", feature.definitions})
	testcheck.NoError(t, err)
	projected, err := framevalue.AdmitSchema(projectedJSON)
	testcheck.ErrorIs(t, err, nil, "projected schema lost an addressed subschema")
	original, err := framevalue.AdmitSchema(method.Output)
	testcheck.NoError(t, err)
	for _, wire := range []string{`{"copy":"kept","value":"kept"}`, `{"copy":42,"value":"kept"}`, `{"copy":"kept"}`, `null`, `42`, `[]`} {
		if (projected.Validate([]byte(wire)) == nil) != (original.Validate([]byte(wire)) == nil) {
			t.Fatalf("relocating the root changed the predicate for %s", wire)
		}
	}
	goSource, err := feature.goProjection(GoOutput{Package: "consumer"})
	testcheck.NoError(t, err)
	directory := t.TempDir()
	for name, body := range map[string][]byte{
		"types.go":             goSource,
		"methods.generated.ts": []byte(feature.renderTypeScript()),
		"consumer_test.go": []byte(`package consumer
import("testing"; json "encoding/json/v2")
func TestRoundTrip(t *testing.T) {
 const wire = "{\"copy\":\"kept\",\"value\":\"kept\"}"
 var decoded Record
 if err:=json.Unmarshal([]byte(wire), &decoded);err!=nil{t.Fatal(err)}
 got,err:=json.Marshal(decoded,json.Deterministic(true))
 if err!=nil||string(got)!=wire{t.Fatalf("original fields changed: %s, %v",got,err)}
 shared:=decoded.Copy
 decoded.Value=shared
 decoded.Copy=decoded.Value
}
`),
		"consumer.ts": []byte(`import type {ReadOutput,Mirror} from "./methods.generated.js";
const original: ReadOutput = {value:"kept",copy:"kept"};
const mirrored: Mirror = "kept";
// @ts-expect-error The copied field still has its original string shape.
const invalid: ReadOutput = {value:"kept",copy:42};
// @ts-expect-error Relocating the shared node must retain its narrowed vocabulary.
const invalidMirror: Mirror = "refused";
void [original,mirrored,invalid,invalidMirror];
`),
	} {
		testcheck.NoError(t, os.WriteFile(filepath.Join(directory, name), body, 0600))
	}
	command := exec.CommandContext(t.Context(), "go", "test", filepath.Join(directory, "types.go"), filepath.Join(directory, "consumer_test.go"))
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("generated Go root consumer: %s\n%v", output, err)
	}
	runTypeScriptConsumer(t, directory)
}

func TestGeneratedAliasChainsHaveOneDeterministicOwner(t *testing.T) {
	t.Parallel()
	const schema = `{
			"$defs":{
				"example.Public":{"$ref":"#/$defs/example.first"},
				"example.first":{"$ref":"#/$defs/example.second"},
				"example.second":{"$ref":"#/$defs/example.third"},
				"example.third":{"$ref":"#/$defs/example.text"},
				"example.text":{"type":"string"}
			},
			"type":"object",
			"properties":{
				"head":{"$ref":"#/$defs/example.Public"},
				"middle":{"$ref":"#/$defs/example.second"},
				"tail":{"$ref":"#/$defs/example.text"}
			},
			"required":["head","middle","tail"],
			"additionalProperties":false
		}`
	directory := t.TempDir()
	read := func(name string) []byte {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(directory, name))
		testcheck.NoError(t, err)
		return data
	}
	original := make(map[string][]byte)
	for iteration := range 24 {
		generateConsumer(t, directory, []projectionSample{{name: "read", schema: schema}})
		for _, name := range []string{"schema/schema.json", "methods.generated.ts", "types.go"} {
			data := read(name)
			if iteration == 0 {
				original[name] = data
			} else if !bytes.Equal(data, original[name]) {
				t.Fatalf("%s changed on repeated generation", name)
			}
		}
	}
	var bundle struct {
		Defs map[string]jsontext.Value `json:"$defs"`
	}
	testcheck.NoError(t, json.Unmarshal(original["schema/schema.json"], &bundle))
	if len(bundle.Defs) != 3 || !sameJSON(bundle.Defs["Public"], []byte(`{"type":"string"}`)) {
		t.Fatalf("unexpected alias definitions: %v", bundle.Defs)
	}
	if !sameJSON(read("capability.json"), read("schema/capability.generated.json")) {
		t.Fatal("projection changed the published descriptor")
	}
	for name, data := range map[string][]byte{
		"consumer_test.go": []byte(`package consumer
const text Public = "kept"
var _ = ReadOutput{Head:text, Middle:text, Tail:text}
`),
		"consumer.ts": []byte(`import type {Public,ReadOutput} from "./methods.generated.js";
const text: Public = "kept";
const output: ReadOutput = {head:text,middle:text,tail:text};
// @ts-expect-error Every alias retains the canonical string shape.
const wrong: ReadOutput["middle"] = 42;
void [output,wrong];
`),
	} {
		testcheck.NoError(t, os.WriteFile(filepath.Join(directory, name), data, 0600))
	}
	command := exec.CommandContext(t.Context(), "go", "test", filepath.Join(directory, "types.go"), filepath.Join(directory, "consumer_test.go"))
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("generated Go alias consumer: %s\n%v", output, err)
	}
	runTypeScriptConsumer(t, directory)
}

func TestGeneratedReferenceSiblingsRetainTheirSchema(t *testing.T) {
	t.Parallel()
	for _, sample := range []struct {
		name, sibling, value string
	}{
		{"constraint", "maxLength", `2`},
		{"annotation", "description", `"The public declaration owns this description."`},
	} {
		t.Run(sample.name, func(t *testing.T) {
			alias, err := json.Marshal(map[string]jsontext.Value{"$ref": []byte(`"#/$defs/example.b"`), sample.sibling: []byte(sample.value)})
			testcheck.NoError(t, err)
			original, err := json.Marshal(map[string]any{
				"$defs": map[string]jsontext.Value{"example.A": alias, "example.b": []byte(`{"type":"string"}`)},
				"$ref":  "#/$defs/example.A",
			})
			testcheck.NoError(t, err)
			directory := t.TempDir()
			generateConsumer(t, directory, []projectionSample{{name: "read", schema: string(original), wire: `"ok"`}})
			bundle, err := os.ReadFile(filepath.Join(directory, "schema", "schema.json"))
			testcheck.NoError(t, err)
			var projected struct {
				Defs map[string]jsontext.Value `json:"$defs"`
			}
			testcheck.NoError(t, json.Unmarshal(bundle, &projected))
			var retained map[string]jsontext.Value
			testcheck.NoError(t, json.Unmarshal(projected.Defs["A"], &retained))
			var target struct {
				Type string `json:"type"`
			}
			testcheck.NoError(t, json.Unmarshal(projected.Defs["B"], &target))
			if string(retained["$ref"]) != `"#/$defs/B"` || string(retained[sample.sibling]) != sample.value || target.Type != "string" {
				t.Fatalf("reference sibling lost its independent schema: %s", bundle)
			}
			root, err := json.Marshal(map[string]any{"$defs": projected.Defs, "$ref": RefPrefix + "ReadOutput"})
			testcheck.NoError(t, err)
			before, err := framevalue.AdmitSchema(original)
			testcheck.NoError(t, err)
			after, err := framevalue.AdmitSchema(root)
			testcheck.NoError(t, err)
			for _, wire := range []string{`""`, `"ok"`, `"long"`, `42`, `false`, `null`} {
				if (before.Validate([]byte(wire)) == nil) != (after.Validate([]byte(wire)) == nil) {
					t.Fatalf("reference sibling changed admission for %s", wire)
				}
			}
			for name, source := range map[string]string{
				"consumer_test.go": "package consumer\nvar _ B = \"ok\"\n",
				"consumer.ts": `import type {ReadOutput} from "./methods.generated.js";
const value: ReadOutput = "ok";
// @ts-expect-error The reference still requires a string.
const wrong: ReadOutput = 42;
void [value,wrong];
`,
			} {
				testcheck.NoError(t, os.WriteFile(filepath.Join(directory, name), []byte(source), 0600))
			}
			command := exec.CommandContext(t.Context(), "go", "test", filepath.Join(directory, "types.go"), filepath.Join(directory, "consumer_test.go"))
			if output, err := command.CombinedOutput(); err != nil {
				t.Fatalf("generated Go reference sibling consumer: %s\n%v", output, err)
			}
			runTypeScriptConsumer(t, directory)
		})
	}
}
