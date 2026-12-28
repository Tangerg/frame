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

func generateConsumer(t *testing.T, directory string, samples []projectionSample) frame.Capability {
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
		output, err := framevalue.ParseJSON([]byte(sample.wire))
		testcheck.NoError(t, err)
		if err := method.ValidateOutput(output); err != nil {
			t.Fatalf("original %s rejects sample: %v", sample.name, err)
		}
	}
	data, err := json.Marshal(capability.Descriptor())
	testcheck.NoError(t, err)
	source := filepath.Join(directory, "capability.json")
	testcheck.NoError(t, os.WriteFile(source, data, 0o600))
	testcheck.NoError(t, Generate(GenerateConfig{Source: source, ArtifactDirectory: filepath.Join(directory, "schema"), TypeScriptDirectory: directory, Go: GoOutput{Path: filepath.Join(directory, "types.go"), Package: "consumer"}}))
	return capability
}

func TestGeneratedGoConsumersPreserveAllAdmittedValues(t *testing.T) {
	t.Parallel()
	samples := []projectionSample{
		{name: "number", schema: `{"type":"number"}`, wire: `9007199254740993`},
		{name: "integer", schema: `{"type":"integer"}`, wire: `18446744073709551616`},
		{name: "unsigned", schema: `{"type":"integer","minimum":0.0,"maximum":18446744073709551615}`, wire: `18446744073709551615`},
		{name: "integerExponent", schema: `{"type":"integer","minimum":0,"maximum":10}`, wire: `1e0`},
		{name: "negativeZero", schema: `{"type":"integer","minimum":-10,"maximum":10}`, wire: `-0`},
		{name: "decimal", schema: `{"type":"number"}`, wire: `2.50`},
		{name: "largeExponent", schema: `{"type":"number"}`, wire: `1e400`},
		{name: "open", schema: `{"type":"object"}`, wire: `{"memo":"kept"}`},
		{name: "mixed", schema: `{"type":"object","properties":{"id":{"type":"string"}},"required":["id"]}`, wire: `{"id":"id-1","memo":9007199254740993}`},
		{name: "nested", schema: `{"type":"object","properties":{"number":{"type":"number"},"body":{"type":"object"},"at":{"type":"string","format":"date-time"}},"required":["number","body","at"],"additionalProperties":false}`, wire: `{"number":2.50,"body":{"memo":"kept"},"at":"2025-01-01T00:00:00.12345678901Z"}`},
		{name: "nullable", schema: `{"type":["number","null"]}`, wire: `1e400`},
		{name: "nullableNull", schema: `{"type":["number","null"]}`, wire: `null`},
		{name: "nullableString", schema: `{"type":["string","null"]}`, wire: `"kept"`},
		{name: "union", schema: `{"oneOf":[{"type":"number"},{"type":"string"}]}`, wire: `"kept"`},
		{name: "nullableField", schema: `{"type":"object","properties":{"value":{"type":["number","null"]}},"additionalProperties":false}`, wire: `{"value":null}`},
		{name: "nullableReferenceField", schema: `{"type":"object","properties":{"value":{"$ref":"#/$defs/Nullable"}},"additionalProperties":false,"$defs":{"Nullable":{"type":["number","null"]}}}`, wire: `{"value":null}`},
		{name: "opaqueField", schema: `{"type":"object","properties":{"value":{}},"additionalProperties":false}`, wire: `{"value":null}`},
		{name: "nullField", schema: `{"type":"object","properties":{"value":{"type":"null"}},"additionalProperties":false}`, wire: `{"value":null}`},
		{name: "absentNullableField", schema: `{"type":"object","properties":{"value":{"type":["number","null"]}},"additionalProperties":false}`, wire: `{}`},
		{name: "anyValue", schema: `true`, wire: `{"value":null}`},
		{name: "memberNames", schema: `{"type":"object","properties":{"":{"type":"number"},"-":{"type":"number"},"a,b":{"type":"number"},"a'b":{"type":"number"},"a\"b":{"type":"number"}},"additionalProperties":false}`, wire: `{"":1,"-":2,"a,b":3,"a'b":4,"a\"b":5}`},
		{name: "unicodeName", schema: `{"type":"object","properties":{"世界":{"type":"string"}},"additionalProperties":false}`, wire: `{"世界":"kept"}`},
		{name: "date", schema: `{"type":"string","format":"date-time","$defs":{"pkg.":{"type":"string"},"Wrapper":{"$ref":"#/$defs/pkg."}}}`, wire: `"2025-01-01T00:00:00Z"`},
		{name: "typedAdditional", schema: `{"type":"object","properties":{"id":{"type":"integer"}},"required":["id"],"additionalProperties":{"type":"string"}}`, wire: `{"id":1,"memo":"ok"}`},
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
	testcheck.NoError(t, os.WriteFile(test, []byte(consumer.String()), 0o600))
	command := exec.CommandContext(t.Context(), "go", "test", filepath.Join(directory, "types.go"), test)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("generated consumer: %s\n%v", output, err)
	}
}

func TestGeneratedTypeScriptConsumersPreserveShapeConstraints(t *testing.T) {
	t.Parallel()
	samples := []projectionSample{
		{name: "array", schema: `{"type":"array","items":{"allOf":[{"type":"string"},{"const":"x"}]}}`, wire: `["x"]`},
		{name: "union", schema: `{"type":"object","properties":{"id":{"type":"string"},"kind":{"type":"string"}},"required":["id"],"oneOf":[{"properties":{"kind":{"const":"a"}},"required":["kind"]},{"properties":{"kind":{"const":"b"}},"required":["kind"]}]}`, wire: `{"id":"id-1","kind":"a"}`},
		{name: "open", schema: `{"type":"object"}`, wire: `{"memo":"kept"}`},
		{name: "nested", schema: `{"$defs":{"Problem":{"type":"object","properties":{"detail":{"type":"string"},"type":{"type":"string"}},"required":["type"],"additionalProperties":false}},"$ref":"#/$defs/Problem","allOf":[{"properties":{"type":{"const":"failed"}},"required":["detail"]}]}`, wire: `{"detail":"explanation","type":"failed"}`},
		{name: "impossible", schema: `{"type":"object","properties":{"id":{"type":"string"}},"required":["id"],"oneOf":[{"properties":{"id":false}}]}`, wire: ""},
		{name: "contradictoryLiteral", schema: `{"type":"string","enum":["a"],"const":"b"}`, wire: ""},
		{name: "forbidden", schema: `false`, wire: ""},
		{name: "exactUnion", schema: `{"oneOf":[{"type":"number"},{"type":"null"}]}`, wire: `1e400`},
		{name: "nullableObject", schema: `{"$defs":{"OptionalRecord":{"type":["object","null"],"properties":{"id":{"type":"string"}}}},"$ref":"#/$defs/OptionalRecord","required":["id"]}`, wire: `null`},
		{name: "requiredAdditional", schema: `{"type":"object","additionalProperties":{"type":"string"},"required":["id"]}`, wire: `{"id":"id-1"}`},
		{name: "applicator", schema: `{"properties":{"id":{"type":"string"}},"required":["id"]}`, wire: `42`},
		{name: "bothUnions", schema: `{"anyOf":[{"type":"string"},{"type":"number"}],"oneOf":[{"type":"string"},{"type":"boolean"}]}`, wire: `"kept"`},
	}
	directory := t.TempDir()
	service := generateConsumer(t, directory, samples)
	source := `import type {ArrayOutput,UnionOutput,OpenOutput,OpenInput,NestedOutput,ExactUnionOutput,ImpossibleOutput,ContradictoryLiteralOutput,ForbiddenOutput,NullableObjectOutput,RequiredAdditionalOutput,ApplicatorOutput,BothUnionsOutput} from "./methods.generated.js";
const array: ArrayOutput = ["x"];
const union: UnionOutput = {id:"id-1",kind:"a"};
const open: OpenOutput = {memo:"kept"};
const input: OpenInput = {body:{k:1}};
const nested: NestedOutput = {detail:"explanation",type:"failed"};
nested.detail.toUpperCase();
// @ts-expect-error Undefined would omit a required property from JSON.
const absent: NestedOutput = {detail:undefined,type:"failed"};
const exact: ExactUnionOutput = 9007199254740993n;
// @ts-expect-error An exact numeric union still excludes strings.
const invalidNumber: ExactUnionOutput = "1e400";
const nullable: NullableObjectOutput = null;
const nullableRecord: NullableObjectOutput = {id:"id-1"};
const requiredAdditional: RequiredAdditionalOutput = {id:"id-1"};
const applicator: ApplicatorOutput = 42;
const bothUnions: BothUnionsOutput = "kept";
// @ts-expect-error A value must satisfy anyOf and oneOf together.
const oneUnion: BothUnionsOutput = 42;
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
void [array,union,open,input,nested,exact,invalidNumber,nullable,nullableRecord,requiredAdditional,applicator,missingId,scalar,missingDetail,impossible,contradictory,forbidden,missingNullableId,invalidAdditional,missingApplicatorId,bothUnions,oneUnion];
`
	testcheck.NoError(t, os.WriteFile(filepath.Join(directory, "consumer.ts"), []byte(source), 0o600))
	declarations, err := TypeScriptDeclarations(service)
	testcheck.NoError(t, err)
	testcheck.NoError(t, os.WriteFile(filepath.Join(directory, "declarations.ts"), declarations, 0o600))
	consumer := strings.Replace(source, "./methods.generated.js", "./declarations.js", 1)
	testcheck.NoError(t, os.WriteFile(filepath.Join(directory, "standalone.ts"), []byte(consumer), 0o600))
	runTypeScriptConsumer(t, directory, "standalone.ts")
}

func runTypeScriptConsumer(t *testing.T, directory string, additional ...string) {
	t.Helper()
	root, err := filepath.Abs("../../..")
	testcheck.NoError(t, err)
	config := struct {
		CompilerOptions map[string]any `json:"compilerOptions"`
		Files           []string       `json:"files"`
	}{
		CompilerOptions: map[string]any{"strict": true, "noEmit": true, "target": "ES2024", "module": "NodeNext", "paths": map[string][]string{"@frame/sdk/json": {filepath.Join(root, "sdk", "typescript", "src", "json.ts")}}}, Files: append([]string{"consumer.ts"}, additional...),
	}
	data, err := json.Marshal(config)
	testcheck.NoError(t, err)
	path := filepath.Join(directory, "tsconfig.json")
	testcheck.NoError(t, os.WriteFile(path, data, 0o600))
	command := exec.CommandContext(t.Context(), filepath.Join(root, "node_modules", ".bin", "tsc"), "-p", path)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("generated TypeScript consumer (run npm ci first): %s\n%v", output, err)
	}
}

func TestGenerationResolvesLocalPointersAndPreservesTheirPredicates(t *testing.T) {
	t.Parallel()
	samples := []projectionSample{
		{name: "escaped", schema: `{"$defs":{"A/B~C":{"type":"string"}},"$ref":"#/$defs/A~1B~0C"}`, wire: `"ok"`},
		{name: "nested", schema: `{"$defs":{"Container":{"type":"object","properties":{"name":{"type":"string"}}}},"$ref":"#/$defs/Container/properties/name"}`, wire: `"ok"`},
		{name: "property", schema: `{"type":"object","properties":{"source":{"type":"string"},"alias":{"$ref":"#/properties/source"}},"additionalProperties":false}`, wire: `{"source":"ok","alias":"ok"}`},
		{name: "legacy", schema: `{"definitions":{"Value":{"type":"string"}},"$ref":"#/definitions/Value"}`, wire: `"ok"`},
		{name: "percent", schema: `{"$defs":{"sp ace":{"type":"string"}},"$ref":"#/$defs/sp%20ace"}`, wire: `"ok"`},
		{name: "recursive", schema: `{"type":"array","items":{"$ref":"#"}}`, wire: `[[],[[]]]`},
		{name: "recursiveObject", schema: `{"type":"object","properties":{"next":{"$ref":"#"}},"required":["next"],"additionalProperties":false}`, wire: ""},
		{name: "nullableReference", schema: `{"type":["string","null"],"$defs":{"Text":{"type":["string","null"]}},"$ref":"#/$defs/Text"}`, wire: `"ok"`},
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
	testcheck.NoError(t, os.WriteFile(filepath.Join(directory, "consumer.ts"), []byte(ts), 0o600))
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
	generateConsumer(t, directory, []projectionSample{{name: "one", schema: string(first), wire: `"ok"`}, {name: "two", schema: string(second), wire: `"ok"`}})
	generateConsumer(t, t.TempDir(), []projectionSample{
		{name: "one", schema: `{"$defs":{"Value":{"const":{"a":1,"b":2}}},"$ref":"#/$defs/Value"}`, wire: `{"a":1,"b":2}`},
		{name: "two", schema: `{"$defs":{"Value":{"const":{"b":2,"a":1}}},"$ref":"#/$defs/Value"}`, wire: `{"a":1,"b":2}`},
	})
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
        document, err := value.ParseJSON([]byte(sample.wire))
        if err != nil { t.Fatal(err) }
        for _, admission := range []error{review.ValidateOutput(document), projected.Validate([]byte(sample.wire)), value.DecodeValue([]byte(sample.wire),&decoded,"review")} {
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
	testcheck.NoError(t, os.WriteFile(test, []byte(goConsumer), 0o600))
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
	testcheck.NoError(t, os.WriteFile(filepath.Join(directory, "consumer.ts"), []byte(typeScriptConsumer), 0o600))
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
	testcheck.NoError(t, os.WriteFile(source, descriptor, 0o600))
	goOutput := GoOutput{Path: filepath.Join(directory, "types.go"), Package: "consumer"}
	testcheck.ErrorIs(t, Generate(GenerateConfig{Source: source, ArtifactDirectory: directory, TypeScriptDirectory: directory, Go: goOutput}), nil, "independently admitted schema documents")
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
	testcheck.NoError(t, Generate(GenerateConfig{Source: source, ArtifactDirectory: directory, TypeScriptDirectory: directory, Go: goOutput}))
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
	testcheck.NoError(t, os.WriteFile(test, []byte(goConsumer), 0o600))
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
	testcheck.NoError(t, os.WriteFile(filepath.Join(directory, "consumer.ts"), []byte(typeScriptConsumer), 0o600))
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
		testcheck.NoError(t, os.WriteFile(filepath.Join(directory, name), body, 0o600))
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
				"example.Öffentlich":{"$ref":"#/$defs/example.first"},
				"example.first":{"$ref":"#/$defs/example.second"},
				"example.second":{"$ref":"#/$defs/example.third"},
				"example.third":{"$ref":"#/$defs/example.text"},
				"example.text":{"type":"string"},
				"example.Left":{"$ref":"#/$defs/example.shared"},
				"example.Right":{"$ref":"#/$defs/example.shared"},
				"example.shared":{"type":"boolean"}
			},
			"type":"object",
			"properties":{
				"head":{"$ref":"#/$defs/example.Öffentlich"},
				"middle":{"$ref":"#/$defs/example.second"},
				"tail":{"$ref":"#/$defs/example.text"},
				"left":{"$ref":"#/$defs/example.Left"},
				"right":{"$ref":"#/$defs/example.Right"}
			},
			"required":["head","middle","tail","left","right"],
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
	if len(bundle.Defs) != 6 || !sameJSON(bundle.Defs["Öffentlich"], []byte(`{"type":"string"}`)) || !sameJSON(bundle.Defs["Shared"], []byte(`{"type":"boolean"}`)) {
		t.Fatalf("unexpected alias definitions: %v", bundle.Defs)
	}
	if !sameJSON(read("capability.json"), read("schema/capability.generated.json")) {
		t.Fatal("projection changed the published descriptor")
	}
	for name, data := range map[string][]byte{
		"consumer_test.go": []byte(`package consumer
const text Öffentlich = "kept"
const shared Shared = true
var _ = ReadOutput{Head:text, Middle:text, Tail:text, Left:shared, Right:shared}
`),
		"consumer.ts": []byte(`import type {Öffentlich,ReadOutput} from "./methods.generated.js";
const text: Öffentlich = "kept";
const output: ReadOutput = {head:text,middle:text,tail:text,left:true,right:true};
// @ts-expect-error Every alias retains the canonical string shape.
const wrong: ReadOutput["middle"] = 42;
void [output,wrong];
`),
	} {
		testcheck.NoError(t, os.WriteFile(filepath.Join(directory, name), data, 0o600))
	}
	command := exec.CommandContext(t.Context(), "go", "test", filepath.Join(directory, "types.go"), filepath.Join(directory, "consumer_test.go"))
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("generated Go alias consumer: %s\n%v", output, err)
	}
	runTypeScriptConsumer(t, directory)
}

func TestGeneratedReferenceSiblingsRetainTheirSchema(t *testing.T) {
	t.Parallel()
	var directory string
	for _, sample := range []struct{ sibling, value string }{
		{"maxLength", `2`},
		{"description", `"The public declaration owns this description."`},
	} {
		alias, err := json.Marshal(map[string]jsontext.Value{"$ref": []byte(`"#/$defs/example.b"`), sample.sibling: []byte(sample.value)})
		testcheck.NoError(t, err)
		original, err := json.Marshal(map[string]any{
			"$defs": map[string]jsontext.Value{"example.A": alias, "example.b": []byte(`{"type":"string"}`)},
			"$ref":  "#/$defs/example.A",
		})
		testcheck.NoError(t, err)
		directory = t.TempDir()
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
			t.Fatalf("%s sibling lost its independent schema: %s", sample.sibling, bundle)
		}
		root, err := json.Marshal(map[string]any{"$defs": projected.Defs, "$ref": RefPrefix + "ReadOutput"})
		testcheck.NoError(t, err)
		before, err := framevalue.AdmitSchema(original)
		testcheck.NoError(t, err)
		after, err := framevalue.AdmitSchema(root)
		testcheck.NoError(t, err)
		for _, wire := range []string{`""`, `"ok"`, `"long"`, `42`, `false`, `null`} {
			if (before.Validate([]byte(wire)) == nil) != (after.Validate([]byte(wire)) == nil) {
				t.Fatalf("%s sibling changed admission for %s", sample.sibling, wire)
			}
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
		testcheck.NoError(t, os.WriteFile(filepath.Join(directory, name), []byte(source), 0o600))
	}
	command := exec.CommandContext(t.Context(), "go", "test", filepath.Join(directory, "types.go"), filepath.Join(directory, "consumer_test.go"))
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("generated Go reference sibling consumer: %s\n%v", output, err)
	}
	runTypeScriptConsumer(t, directory)
}
