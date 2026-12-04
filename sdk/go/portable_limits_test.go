package frame_test

import (
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
	"github.com/Tangerg/scope/jsonschema"
)

func TestPortableDescriptorLimitsPrecedeCompilationAndCannotBeReconfigured(t *testing.T) {
	limits := frame.CurrentPortableProfile().Limits
	duplicate := limits
	duplicate.MaxDescriptorBytes = 1
	if frame.CurrentPortableProfile().Limits != limits {
		t.Fatal("profile projection changed the owner")
	}
	for _, test := range []struct {
		name string
		raw  string
	}{
		{"bytes", `{"description":"` + strings.Repeat("a", limits.MaxDescriptorBytes-len(`{"description":""}`)) + `"}`},
		{"nodes", `[` + strings.Repeat("0,", limits.MaxDescriptorNodes-2) + `0]`},
		{"depth", strings.Repeat("[", limits.MaxJSONDepth-1) + `0` + strings.Repeat("]", limits.MaxJSONDepth-1)},
	} {
		t.Run(test.name, func(t *testing.T) {
			if err := framevalue.CheckDescriptor([]byte(test.raw)); err != nil {
				t.Fatalf("exact boundary: %v", err)
			}
			var tooLarge string
			switch test.name {
			case "bytes":
				tooLarge = test.raw + " "
			case "nodes":
				tooLarge = test.raw[:len(test.raw)-1] + ",0]"
			case "depth":
				tooLarge = "[" + test.raw + "]"
			}
			if err := framevalue.CheckDescriptor([]byte(tooLarge)); !errors.Is(err, framevalue.ErrLimit) {
				t.Fatalf("over boundary: %v", err)
			}
		})
	}
	methods := make([]frame.MethodDescriptor, limits.MaxMethods+1)
	for index := range methods {
		methods[index] = testMethod("limit/read/"+strconv.Itoa(index), frame.Query)
	}
	config := "limits"
	if _, err := frame.NewCapability(config, methods[:limits.MaxMethods]...); err != nil {
		t.Fatalf("exact method capacity: %v", err)
	}
	if _, err := frame.NewCapability(config, methods...); !errors.Is(err, framevalue.ErrLimit) {
		t.Fatalf("over method capacity: %v", err)
	}
	method := testMethod("limit/read", frame.Query)
	method.Description = strings.Repeat("x", limits.MaxDescriptorBytes)
	if _, err := frame.AdmitMethod(method); !errors.Is(err, framevalue.ErrLimit) {
		t.Fatalf("typed constructor bypassed total descriptor budget: %v", err)
	}
}

func TestCapabilityBoundsRawSchemasAndTheCompleteMethodSet(t *testing.T) {
	maximum := framevalue.PortableLimits().MaxDescriptorBytes
	first := testMethod("records/read", frame.Query)
	first.Output = []byte("true" + strings.Repeat(" ", maximum))
	if _, err := frame.AdmitMethod(first); !errors.Is(err, framevalue.ErrLimit) {
		t.Fatalf("standalone raw schema: %v", err)
	}
	if _, err := frame.NewCapability("records", first); !errors.Is(err, framevalue.ErrLimit) {
		t.Fatalf("nested raw schema: %v", err)
	}

	invalid := first
	invalid.Name = ""
	if _, err := frame.NewCapability("records", invalid); !errors.Is(err, framevalue.ErrLimit) {
		t.Fatalf("capability raw budget must precede method admission: %v", err)
	}
	if _, err := frame.AdmitMethod(invalid); err == nil || errors.Is(err, framevalue.ErrLimit) {
		t.Fatalf("standalone method header must precede its raw budget: %v", err)
	}

	first.Output = []byte("true")
	first.Description = strings.Repeat("x", maximum/2)
	second := first
	second.Name = "records/write"
	for _, method := range []frame.MethodDescriptor{first, second} {
		if _, err := frame.AdmitMethod(method); err != nil {
			t.Fatalf("individually bounded method: %v", err)
		}
	}
	if _, err := frame.NewCapability("records", first, second); !errors.Is(err, framevalue.ErrLimit) {
		t.Fatalf("combined descriptor: %v", err)
	}
}

func referenceChain(depth int, duplicate bool) []byte {
	defs := map[string]any{"d0": true}
	for index := 1; index < depth; index++ {
		ref := map[string]any{"$ref": "#/$defs/d" + strconv.Itoa(index-1)}
		if duplicate {
			defs["d"+strconv.Itoa(index)] = map[string]any{"allOf": []any{ref, ref}}
		} else {
			defs["d"+strconv.Itoa(index)] = ref
		}
	}
	raw, err := json.Marshal(map[string]any{"$defs": defs, "$ref": "#/$defs/d" + strconv.Itoa(depth-1)})
	if err != nil {
		panic(err)
	}
	return raw
}

func TestPortableSchemaReferencesHaveFiniteAdmissionWork(t *testing.T) {
	for _, raw := range []string{
		`{"$ref":"#"}`,
		`{"anyOf":[true,{"$ref":"#"}]}`,
		`{"$defs":{"a":{"$ref":"#/$defs/b"},"b":{"allOf":[{"$ref":"#/$defs/a"}]}},"$ref":"#/$defs/a"}`,
		`{"$ref":"https://example.invalid/schema"}`,
		`{"$id":"https://example.invalid/local","type":"string"}`,
	} {
		if _, err := framevalue.AdmitSchema([]byte(raw)); err == nil {
			t.Fatalf("unsupported reference graph admitted: %s", raw)
		}
	}
	limits := frame.CurrentPortableProfile().Limits
	if _, err := framevalue.AdmitSchema(referenceChain(limits.MaxReferenceDepth-1, false)); err != nil {
		t.Fatalf("exact reference depth: %v", err)
	}
	if _, err := framevalue.AdmitSchema(referenceChain(limits.MaxReferenceDepth, false)); !errors.Is(err, framevalue.ErrLimit) {
		t.Fatalf("deep reference chain: %v", err)
	}
	if _, err := framevalue.AdmitSchema(referenceChain(14, true)); !errors.Is(err, framevalue.ErrLimit) {
		t.Fatalf("exponential reference graph: %v", err)
	}
	refs := make([]any, limits.MaxReferences+1)
	for index := range refs {
		refs[index] = map[string]any{"$ref": "#/$defs/value"}
	}
	raw, err := json.Marshal(map[string]any{"$defs": map[string]any{"value": true}, "allOf": refs})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := framevalue.AdmitSchema(raw); !errors.Is(err, framevalue.ErrLimit) {
		t.Fatalf("reference count: %v", err)
	}
}

func nestedObject(depth int) []byte {
	return []byte(strings.Repeat(`{"next":`, depth-1) + `{}` + strings.Repeat("}", depth-1))
}

func TestPortableRecursiveSchemaBoundsQueryOutputAndStreamBeforeValidation(t *testing.T) {
	shape := jsontext.Value(`{"type":"object","properties":{"next":{"$ref":"#"}},"additionalProperties":false}`)
	method, err := frame.AdmitMethod(frame.MethodDescriptor{Name: "tree/read", Kind: frame.Query, Target: "workspace", Input: shape, Output: shape, Stream: shape})
	if err != nil {
		t.Fatal(err)
	}
	for _, depth := range []int{3, framevalue.PortableLimits().MaxJSONDepth, framevalue.PortableLimits().MaxJSONDepth + 1} {
		raw := nestedObject(depth)
		input, err := framevalue.ParseJSON(raw)
		if err != nil {
			t.Fatal(err)
		}
		for name, err := range map[string]error{"input": method.ValidateInput(input), "output": method.ValidateOutput(raw), "chunk": method.ValidateChunk(raw)} {
			if depth <= framevalue.PortableLimits().MaxJSONDepth && err != nil {
				t.Fatalf("%s depth %d: %v", name, depth, err)
			}
			if depth > framevalue.PortableLimits().MaxJSONDepth && !errors.Is(err, framevalue.ErrLimit) {
				t.Fatalf("%s excessive depth: %v", name, err)
			}
		}
	}
	branching, err := framevalue.AdmitSchema([]byte(`{"type":"object","allOf":[{"properties":{"next":{"$ref":"#"}}},{"properties":{"next":{"$ref":"#"}}}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if err := branching.Validate(nestedObject(4)); err != nil {
		t.Fatalf("bounded structural recursion: %v", err)
	}
	if err := branching.Validate(nestedObject(40)); !errors.Is(err, framevalue.ErrLimit) {
		t.Fatalf("recursive evaluation work: %v", err)
	}
}

func TestPortableNumericLimitsKeepWideEvidenceWithoutExpandingHostileExponents(t *testing.T) {
	limits := frame.CurrentPortableProfile().Limits
	numbers := []string{"-9223372036854775808", "18446744073709551615", "1.2300e-10", "1e" + strconv.Itoa(limits.MaxAbsExponent), strings.Repeat("9", limits.MaxNumberBytes)}
	method := testMethod("number/read", frame.Query)
	method.Output, method.Stream = []byte(`{"type":"number"}`), []byte(`{"type":"number"}`)
	contract, err := frame.AdmitMethod(method)
	if err != nil {
		t.Fatal(err)
	}
	for _, raw := range numbers {
		if err := contract.ValidateOutput([]byte(raw)); err != nil {
			t.Fatalf("normal exact number %s: %v", raw[:min(len(raw), 32)], err)
		}
		if err := contract.ValidateChunk([]byte(raw)); err != nil {
			t.Fatal(err)
		}
	}
	for _, raw := range []string{"1e1000000000", "1e-1000000000", "1e" + strconv.Itoa(limits.MaxAbsExponent+1), strings.Repeat("9", limits.MaxNumberBytes+1)} {
		input, err := framevalue.ParseJSON([]byte(`{"revision":` + raw + `}`))
		if err != nil {
			t.Fatal(err)
		}
		for name, err := range map[string]error{"input": contract.ValidateInput(input), "output": contract.ValidateOutput([]byte(raw)), "stream": contract.ValidateChunk([]byte(raw))} {
			if !errors.Is(err, framevalue.ErrLimit) {
				t.Fatalf("%s hostile number: %v", name, err)
			}
		}
		for _, keyword := range []string{"minimum", "maximum", "const"} {
			if _, err := framevalue.AdmitSchema(fmt.Appendf(nil, `{"%s":%s}`, keyword, raw)); !errors.Is(err, framevalue.ErrLimit) {
				t.Fatalf("schema %s hostile number: %v", keyword, err)
			}
		}
		if _, err := framevalue.AdmitSchema([]byte(`{"enum":[` + raw + `]}`)); !errors.Is(err, framevalue.ErrLimit) {
			t.Fatalf("schema enum hostile number: %v", err)
		}
	}
}

func TestPortableValueBudgetsPreserveLargeConsumerPayloads(t *testing.T) {
	// This is the actual public embedding projection: a space and a batch of vectors.
	type embeddings struct {
		Space   string      `json:"space"`
		Vectors [][]float32 `json:"vectors"`
	}
	derived, err := jsonschema.For[embeddings]()
	if err != nil {
		t.Fatal(err)
	}
	schema, err := framevalue.AdmitSchema(derived.JSON())
	if err != nil {
		t.Fatal(err)
	}
	output := embeddings{Space: "captured-model", Vectors: make([][]float32, 64)}
	for index := range output.Vectors {
		output.Vectors[index] = make([]float32, 3072)
	}
	raw, err := json.Marshal(output)
	if err != nil {
		t.Fatal(err)
	}
	if err := schema.Validate(raw); err != nil {
		t.Fatalf("64 x 3072 vector response: %v", err)
	}
	chat, err := framevalue.AdmitSchema([]byte(`{"type":"object","properties":{"messages":{"type":"array","items":{"type":"object","properties":{"role":{"enum":["user","assistant"]},"content":{"type":"string"}}}}},"required":["messages"]}`))
	if err != nil {
		t.Fatal(err)
	}
	messages := make([]map[string]string, 128)
	for index := range messages {
		messages[index] = map[string]string{"role": "user", "content": strings.Repeat("x", 16*1024)}
	}
	raw, err = json.Marshal(map[string]any{"messages": messages})
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) <= framevalue.PortableLimits().MaxDescriptorBytes {
		t.Fatal("fixture must exercise payload bytes beyond the descriptor limit")
	}
	if err := chat.Validate(raw); err != nil {
		t.Fatalf("large caller-budgeted chat request: %v", err)
	}
}

func TestPortablePatternsHaveNoAuthorControlledBacktracking(t *testing.T) {
	for _, pattern := range []string{`\S`, `^[0-9a-fA-F]{40}$`, `^mem_[0-9a-f]{32}$`} {
		raw, _ := json.Marshal(map[string]string{"type": "string", "pattern": pattern})
		if _, err := framevalue.AdmitSchema(raw); err != nil {
			t.Fatalf("fixed pattern %q: %v", pattern, err)
		}
	}
	for _, pattern := range []string{`(a+)+$`, `a|aa`, `a*`, `a{1,100}`, `(a)\1`, `a{1000000000}`} {
		raw, _ := json.Marshal(map[string]string{"type": "string", "pattern": pattern})
		if _, err := framevalue.AdmitSchema(raw); err == nil {
			t.Fatalf("unbounded pattern admitted: %q", pattern)
		}
	}
}

func TestPortableEqualityWorkIncludesTextAndOnlyChargesRelevantSchemas(t *testing.T) {
	large := strings.Repeat("x", framevalue.PortableLimits().MaxEqualityWork/8)
	values := []any{"a" + large, "b" + large, "c" + large, "d" + large}
	raw, err := json.Marshal(map[string]any{"enum": values})
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) >= framevalue.PortableLimits().MaxDescriptorBytes {
		t.Fatal("enum fixture must fit the descriptor byte budget")
	}
	if _, err := framevalue.AdmitSchema(raw); !errors.Is(err, framevalue.ErrLimit) || !strings.Contains(err.Error(), "equality work") {
		t.Fatalf("enum text comparison budget: %v", err)
	}
	for _, count := range []int{3, 4} {
		repeated := make([]string, count)
		for index := range repeated {
			repeated[index] = large
		}
		encoded, err := json.Marshal(map[string]any{"enum": repeated})
		if err != nil {
			t.Fatal(err)
		}
		_, err = framevalue.AdmitSchema(encoded)
		if count == 3 && err != nil || count == 4 && !errors.Is(err, framevalue.ErrLimit) {
			t.Fatalf("repeated enum %d comparison budget: %v", count, err)
		}
	}
	unique, err := framevalue.AdmitSchema([]byte(`{"type":"array","uniqueItems":true}`))
	if err != nil {
		t.Fatal(err)
	}
	ordinary, err := framevalue.AdmitSchema([]byte(`{"type":"array"}`))
	if err != nil {
		t.Fatal(err)
	}
	keys := make([]any, len(values))
	for index := range keys {
		keys[index] = map[string]int{strconv.Itoa(index) + large: index}
	}
	numbers := []byte("[" + strings.Repeat(strings.Repeat("9", 512)+",", 63) + strings.Repeat("8", 512) + "]")
	for name, value := range map[string]any{"strings": values, "keys": keys} {
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		if err := ordinary.Validate(raw); err != nil {
			t.Fatalf("ordinary %s payload: %v", name, err)
		}
		if err := unique.Validate(raw); !errors.Is(err, framevalue.ErrLimit) || !strings.Contains(err.Error(), "equality work") {
			t.Fatalf("unique %s comparison budget: %v", name, err)
		}
	}
	if err := ordinary.Validate(numbers); err != nil {
		t.Fatal(err)
	}
	if err := unique.Validate(numbers); !errors.Is(err, framevalue.ErrLimit) || !strings.Contains(err.Error(), "equality work") {
		t.Fatalf("number literal comparison budget: %v", err)
	}
	if err := unique.Validate([]byte(`[1,2,3]`)); err != nil {
		t.Fatalf("normal uniqueness predicate: %v", err)
	}
	if err := unique.Validate([]byte(`[1,1]`)); err == nil || errors.Is(err, framevalue.ErrLimit) {
		t.Fatalf("duplicate verdict must remain the schema engine's: %v", err)
	}
}

func TestSchemaSizeConstraintsUseExactNonnegativeIntegers(t *testing.T) {
	data, err := os.ReadFile("value/testdata/schema_sizes.json")
	if err != nil {
		t.Fatal(err)
	}
	var samples []struct {
		Literal  string `json:"literal"`
		Admitted bool   `json:"admitted"`
	}
	if err := json.Unmarshal(data, &samples); err != nil {
		t.Fatal(err)
	}
	for _, sample := range samples {
		for _, keyword := range []string{"minLength", "maxLength", "minItems", "maxItems", "minProperties", "maxProperties"} {
			_, err := framevalue.AdmitSchema([]byte(fmt.Sprintf("{%q:%s}", keyword, sample.Literal)))
			if (err == nil) != sample.Admitted {
				t.Errorf("%s %s admission: %v", keyword, sample.Literal, err)
			}
		}
	}
}
