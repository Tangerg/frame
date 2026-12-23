package frame_test

import (
	"context"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
	"github.com/Tangerg/scope/jsonschema"
)

func TestCapabilityDecodingRequiresDeclaredPrimitiveFields(t *testing.T) {
	contract := testCapability(t, testMethod("acme/read", frame.Query))
	for _, absent := range []bool{false, true} {
		data, err := jsonv2.Marshal(contract.Descriptor())
		testcheck.NoError(t, err)
		var descriptor map[string]jsontext.Value
		testcheck.NoError(t, jsonv2.Unmarshal(data, &descriptor))
		var methods []map[string]jsontext.Value
		testcheck.NoError(t, jsonv2.Unmarshal(descriptor["methods"], &methods))
		if absent {
			delete(methods[0], "description")
		} else {
			methods[0]["description"] = jsontext.Value("null")
		}
		descriptor["methods"], err = jsonv2.Marshal(methods)
		testcheck.NoError(t, err)
		data, err = jsonv2.Marshal(descriptor)
		testcheck.NoError(t, err)
		if _, err := frame.ParseCapability(data); err == nil {
			t.Fatalf("description absence/null became empty prose: %s", data)
		}
	}
}

func testMethod(name string, kind frame.MethodKind) frame.MethodDescriptor {
	return frame.MethodDescriptor{Name: name, Kind: kind, Target: "workspace", Description: "Method.", Input: []byte(`{"type":"object","properties":{"revision":{"type":"integer"}},"required":["revision"],"additionalProperties":false}`), Output: []byte(`{"type":"string"}`)}
}

func testCapability(t *testing.T, methods ...frame.MethodDescriptor) frame.Capability {
	t.Helper()
	contract, err := frame.AdmitCapability(frame.CapabilityDescriptor{Protocol: frame.CapabilityProtocol, Reference: "acme/records", Methods: methods})
	testcheck.NoError(t, err)
	return contract
}

func TestCapabilityOwnsAnImmutableCanonicalContract(t *testing.T) {
	read, err := frame.AdmitMethod(testMethod("acme/read", frame.Query))
	testcheck.NoError(t, err)
	write, err := frame.AdmitMethod(testMethod("acme/write", frame.Command))
	testcheck.NoError(t, err)
	methods := []frame.MethodDescriptor{write.Descriptor(), read.Descriptor()}
	contract := testCapability(t, methods...)
	methods[0].Input[0] = 'x'
	projection := contract.Descriptor()
	if projection.Methods[0].Name != read.Name() || projection.Methods[1].Input[0] == 'x' {
		t.Fatal("capability borrowed mutable author input")
	}
	projection.Methods[0].Input[0] = 'x'
	if contract.Descriptor().Methods[0].Input[0] == 'x' {
		t.Fatal("projection changed the capability owner")
	}
	handles := contract.Methods()
	if contract.Reference() != projection.Reference || handles[0].Name() != read.Name() || handles[1].Name() != write.Name() {
		t.Fatal("method enumeration disagrees with the canonical descriptor")
	}
	handles[0] = write
	handles[1] = frame.Method{}
	if original, ok := contract.Method(read.Name()); !ok || original.Identity() != read.Identity() || !contract.Methods()[1].Valid() {
		t.Fatal("replacing an enumerated handle changed the admitted contract")
	}
	prose := write.Descriptor()
	prose.Description = "Revised prose."
	testcheck.Equal(t, testCapability(t, read.Descriptor(), prose).Identity(), contract.Identity(), "method order or prose changed callable identity")
	encoded, err := jsonv2.Marshal(contract.Descriptor())
	testcheck.NoError(t, err)
	parsed, err := frame.ParseCapability(encoded)
	if err != nil || parsed.Identity() != contract.Identity() {
		t.Fatalf("generated projection changed callable identity: %v", err)
	}
	for _, change := range []struct {
		name   string
		change func(*frame.CapabilityDescriptor)
	}{
		{"reference", func(d *frame.CapabilityDescriptor) { d.Reference = "acme/other" }},
		{"target", func(d *frame.CapabilityDescriptor) { d.Methods[0].Target = "installation" }},
		{"kind", func(d *frame.CapabilityDescriptor) { d.Methods[0].Kind = frame.Command }},
		{"required set", func(d *frame.CapabilityDescriptor) { d.Methods = d.Methods[:1] }},
	} {
		t.Run(change.name, func(t *testing.T) {
			descriptor := contract.Descriptor()
			change.change(&descriptor)
			data, err := jsonv2.Marshal(descriptor)
			testcheck.NoError(t, err)
			changed, err := frame.ParseCapability(data)
			if err != nil || changed.Identity() == contract.Identity() {
				t.Fatalf("changed callable identity was lost: %v", err)
			}
		})
	}
}

func TestCapabilityRefusesInvalidDeclarationsWithoutActivation(t *testing.T) {
	method, err := frame.AdmitMethod(testMethod("acme/read", frame.Query))
	testcheck.NoError(t, err)
	contract := testCapability(t, method.Descriptor())
	for _, change := range []func(*frame.CapabilityDescriptor){
		func(d *frame.CapabilityDescriptor) { d.Protocol = "old" },
		func(d *frame.CapabilityDescriptor) { d.Reference = "has space" },
		func(d *frame.CapabilityDescriptor) { d.Methods = nil },
		func(d *frame.CapabilityDescriptor) { d.Methods = append(d.Methods, d.Methods[0]) },
		func(d *frame.CapabilityDescriptor) { d.Methods[0].Input = []byte(`{}`) },
		func(d *frame.CapabilityDescriptor) {
			d.Methods[0].Output = []byte(`{"type":"null"}`)
			next := testMethod("acme/write", frame.Command)
			next.Input = d.Methods[0].Output
			d.Methods = append(d.Methods, next)
		},
		func(d *frame.CapabilityDescriptor) {
			d.Methods[0].Output = []byte(`{"$ref":"https://invalid.example/schema"}`)
		},
	} {
		descriptor := contract.Descriptor()
		change(&descriptor)
		data, err := jsonv2.Marshal(descriptor)
		testcheck.NoError(t, err)
		if _, err := frame.ParseCapability(data); err == nil {
			t.Fatalf("invalid declaration admitted: %s", data)
		}
	}
	data, err := jsonv2.Marshal(contract.Descriptor())
	testcheck.NoError(t, err)
	data = append(data[:len(data)-1], []byte(`,"extra":true}`)...)
	_, err = frame.ParseCapability(data)
	testcheck.Error(t, err, "unknown declaration member admitted")
}

func TestMethodOwnsStructuralAdmissionAndImmutableIdentity(t *testing.T) {
	descriptor := testMethod("acme/read", frame.Query)
	method, err := frame.AdmitMethod(descriptor)
	testcheck.NoError(t, err)
	original := method.Identity()
	descriptor.Input[0] = 'x'
	descriptor.Output[0] = 'x'
	projection := method.Descriptor()
	projection.Input[0] = 'x'
	projection.Output[0] = 'x'
	testcheck.Equal(t, method.Identity(), original, "mutable projection changed identity")
	for _, raw := range []string{`{}`, `{"revision":null}`, `{"revision":"one"}`, `{"revision":1,"extra":true}`} {
		input, err := framevalue.ParseJSON([]byte(raw))
		testcheck.NoError(t, err)
		if err := method.ValidateInput(input); err == nil {
			t.Fatalf("invalid input admitted: %s", raw)
		}
	}
	testcheck.Error(t, method.ValidateInput(framevalue.JSON{}), "unadmitted input accepted")
	input, err := framevalue.ParseJSON([]byte(`{"revision":9007199254740993}`))
	testcheck.NoError(t, err)
	testcheck.NoError(t, method.ValidateInput(input))
	testcheck.Equal(t, string(input.Bytes()), `{"revision":9007199254740993}`, "structural admission changed received number")
	output := parsedJSON(t, `"value"`)
	testcheck.NoError(t, method.ValidateOutput(output))
	for _, invalid := range []framevalue.JSON{parsedJSON(t, `null`), parsedJSON(t, `7`), parsedJSON(t, `{}`), {}} {
		if err := method.ValidateOutput(invalid); err == nil {
			t.Fatalf("invalid output admitted: %s", invalid)
		}
	}
	// Descriptors may be rendered while the same admitted schemas serve calls.
	var workers sync.WaitGroup
	for range 8 {
		workers.Go(func() {
			for range 20 {
				projected := method.Descriptor()
				projected.Input[0] = 'x'
				if method.Identity() != original {
					t.Error("concurrent projection changed identity")
				}
				testcheck.Check(t, method.ValidateInput(input))
				testcheck.Check(t, method.ValidateOutput(output))
			}
		})
	}
	workers.Wait()
}

func TestMethodRefusesInvalidLocalMetadata(t *testing.T) {
	for _, test := range []struct {
		name   string
		change func(*frame.MethodDescriptor)
	}{
		{"missing name", func(d *frame.MethodDescriptor) { d.Name = "" }},
		{"control in name", func(d *frame.MethodDescriptor) { d.Name = "acme/\x00read" }},
		{"oversized name", func(d *frame.MethodDescriptor) { d.Name = strings.Repeat("a", 257) }},
		{"invalid utf8", func(d *frame.MethodDescriptor) { d.Name = "\xff" }},
		{"space in target", func(d *frame.MethodDescriptor) { d.Target = "work space" }},
		{"unknown kind", func(d *frame.MethodDescriptor) { d.Kind = "other" }},
		{"missing schema", func(d *frame.MethodDescriptor) { d.Input = nil }},
		{"nullable input", func(d *frame.MethodDescriptor) { d.Input = []byte(`{"type":["object","null"]}`) }},
		{"remote input reference", func(d *frame.MethodDescriptor) { d.Input = []byte(`{"$ref":"https://invalid.example/schema"}`) }},
		{"unresolved output", func(d *frame.MethodDescriptor) { d.Output = []byte(`{"$ref":"#/$defs/missing"}`) }},
	} {
		t.Run(test.name, func(t *testing.T) {
			descriptor := testMethod("acme/read", frame.Query)
			test.change(&descriptor)
			_, err := frame.AdmitMethod(descriptor)
			testcheck.Error(t, err, "invalid local metadata admitted")
		})
	}
}

func TestBooleanOutputContractRejectsIntegerEvidence(t *testing.T) {
	descriptor := testMethod("acme/read", frame.Query)
	descriptor.Output = []byte(`{"type":"boolean"}`)
	method, err := frame.AdmitMethod(descriptor)
	testcheck.NoError(t, err)
	testcheck.NoError(t, method.ValidateOutput(parsedJSON(t, `true`)))
	for _, value := range []string{`1`, `18446744073709551615`, `-9223372036854775808`} {
		if err := method.ValidateOutput(parsedJSON(t, value)); err == nil {
			t.Fatalf("boolean contract admitted integer %s", value)
		}
	}
}

func TestInvocationRetainsOriginalCommandIdentityAcrossMethodValidation(t *testing.T) {
	method, err := frame.NewMethod[string, string](frame.MethodConfig{Name: "document.replace", Kind: frame.Command})
	testcheck.NoError(t, err)
	input, err := framevalue.EncodeJSON("original")
	testcheck.NoError(t, err)
	const identity = "caller-owned-effect"
	command, err := frame.NewCommandInvocation(identity, method.Name(), input)
	testcheck.NoError(t, err)
	command, err = method.AdmitInvocation(command)
	testcheck.NoError(t, err)
	if command.CommandID() != identity || command.Input() != input || command.Kind() != frame.Command {
		t.Fatal("command projection changed its original evidence")
	}
	other, err := frame.NewMethod[string, bool](frame.MethodConfig{Name: method.Name(), Kind: frame.Command})
	testcheck.NoError(t, err)
	_, err = other.AdmitInvocation(command)
	testcheck.ErrorIs(t, err, frame.ErrContractMismatch, "relay changed the reply contract of an admitted command")
	query, err := frame.NewQueryInvocation(method.Name(), input)
	testcheck.NoError(t, err)
	_, err = method.AdmitInvocation(query)
	testcheck.ErrorIs(t, err, frame.ErrContractMismatch, "query invocation admitted for a command")
	_, err = method.AdmitInvocation(frame.Invocation{})
	testcheck.ErrorIs(t, err, frame.ErrContractMismatch, "zero invocation admitted")
}

func TestInvocationConstructorsRejectInvalidEvidenceAndCountUnicodeCharacters(t *testing.T) {
	input, err := framevalue.EncodeJSON("input")
	testcheck.NoError(t, err)
	maximum := frame.MaxCommandIDCharacters
	for _, id := range []string{"", strings.Repeat("x", maximum+1), strings.Repeat("界", maximum+1), string([]byte{0xff})} {
		_, err := frame.NewCommandInvocation(id, "write", input)
		testcheck.Error(t, err, "invalid command identity admitted")
	}
	for _, id := range []string{strings.Repeat("x", maximum), strings.Repeat("界", maximum), strings.Repeat("𐀀", maximum)} {
		invocation, err := frame.NewCommandInvocation(id, "write", input)
		if err != nil || invocation.CommandID() != id {
			t.Fatalf("valid Unicode identity rejected or changed: %v", err)
		}
	}
	for _, member := range []string{"", "contains space", string([]byte{0xff})} {
		_, err := frame.NewQueryInvocation(member, input)
		testcheck.Error(t, err, "invalid member admitted")
	}
	_, err = frame.NewQueryInvocation("read", framevalue.JSON{})
	testcheck.Error(t, err, "invalid input admitted")
}

type opaqueCause []string

func (opaqueCause) Error() string { panic("cause must not be formatted") }
func (opaqueCause) Is(error) bool { panic("cause must not be classified") }
func (opaqueCause) As(any) bool   { panic("cause must not be inspected") }
func (opaqueCause) Unwrap() error { panic("cause must not be traversed") }

func TestCancellationPreservesCategoryAndCauseWithoutDiagnostics(t *testing.T) {
	cause := opaqueCause{"original failure"}
	for _, category := range []error{context.Canceled, context.DeadlineExceeded} {
		t.Run(category.Error(), func(t *testing.T) {
			var ctx context.Context
			if category == context.Canceled {
				owned, cancel := context.WithCancelCause(t.Context())
				cancel(cause)
				ctx = owned
			} else {
				owned, cancel := context.WithDeadlineCause(t.Context(), time.Time{}, cause)
				defer cancel()
				ctx = owned
			}
			err := frame.ContextError(ctx)
			if !errors.Is(err, category) {
				t.Fatal("cancellation category was lost")
			}
			retained, ok := errors.AsType[opaqueCause](err)
			if !ok || len(retained) != len(cause) || &retained[0] != &cause[0] {
				t.Fatal("original cancellation cause was replaced")
			}
		})
	}
	if frame.ContextError(t.Context()) != nil {
		t.Fatal("active context reported cancellation")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := frame.ContextError(ctx); err != context.Canceled {
		t.Fatalf("cancellation without a cause was rewrapped: %#v", err)
	}
}

func testContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func TestPortableDescriptorLimitsPrecedeCompilation(t *testing.T) {
	limits := frame.CurrentPortableProfile().Limits
	for _, test := range []struct {
		name string
		raw  string
	}{
		{"bytes", `{"description":"` + strings.Repeat("a", limits.MaxDescriptorBytes-len(`{"description":""}`)) + `"}`},
		{"nodes", `[` + strings.Repeat("0,", limits.MaxDescriptorNodes-2) + `0]`},
		{"depth", strings.Repeat("[", limits.MaxJSONDepth-1) + `0` + strings.Repeat("]", limits.MaxJSONDepth-1)},
	} {
		t.Run(test.name, func(t *testing.T) {
			testcheck.ErrorIs(t, framevalue.CheckDescriptor([]byte(test.raw)), nil, "exact boundary")
			var tooLarge string
			switch test.name {
			case "bytes":
				tooLarge = test.raw + " "
			case "nodes":
				tooLarge = test.raw[:len(test.raw)-1] + ",0]"
			case "depth":
				tooLarge = "[" + test.raw + "]"
			}
			testcheck.ErrorIs(t, framevalue.CheckDescriptor([]byte(tooLarge)), framevalue.ErrLimit, "over boundary")
		})
	}
	methods := make([]frame.MethodDescriptor, limits.MaxMethods+1)
	for index := range methods {
		methods[index] = testMethod("limit/read/"+strconv.Itoa(index), frame.Query)
	}
	config := "limits"
	_, err := frame.AdmitCapability(frame.CapabilityDescriptor{Protocol: frame.CapabilityProtocol, Reference: config, Methods: methods[:limits.MaxMethods]})
	testcheck.ErrorIs(t, err, nil, "exact method capacity")
	_, err = frame.AdmitCapability(frame.CapabilityDescriptor{Protocol: frame.CapabilityProtocol, Reference: config, Methods: methods})
	testcheck.ErrorIs(t, err, framevalue.ErrLimit, "over method capacity")
	method := testMethod("limit/read", frame.Query)
	method.Description = strings.Repeat("x", limits.MaxDescriptorBytes)
	_, err = frame.AdmitMethod(method)
	testcheck.ErrorIs(t, err, framevalue.ErrLimit, "typed constructor bypassed total descriptor budget")
}

func TestCapabilityBoundsRawSchemasAndTheCompleteMethodSet(t *testing.T) {
	maximum := framevalue.PortableLimits().MaxDescriptorBytes
	first := testMethod("records/read", frame.Query)
	first.Output = []byte("true" + strings.Repeat(" ", maximum))
	_, err := frame.AdmitMethod(first)
	testcheck.ErrorIs(t, err, framevalue.ErrLimit, "standalone raw schema")
	_, err = frame.AdmitCapability(frame.CapabilityDescriptor{Protocol: frame.CapabilityProtocol, Reference: "records", Methods: []frame.MethodDescriptor{first}})
	testcheck.ErrorIs(t, err, framevalue.ErrLimit, "nested raw schema")

	invalid := first
	invalid.Name = ""
	_, err = frame.AdmitCapability(frame.CapabilityDescriptor{Protocol: frame.CapabilityProtocol, Reference: "records", Methods: []frame.MethodDescriptor{invalid}})
	testcheck.ErrorIs(t, err, framevalue.ErrLimit, "capability raw budget must precede method admission")
	if _, err := frame.AdmitMethod(invalid); err == nil || errors.Is(err, framevalue.ErrLimit) {
		t.Fatalf("standalone method header must precede its raw budget: %v", err)
	}

	first.Output = []byte("true")
	first.Description = strings.Repeat("x", maximum/2)
	second := first
	second.Name = "records/write"
	var admitted []frame.Method
	for _, descriptor := range []frame.MethodDescriptor{first, second} {
		method, err := frame.AdmitMethod(descriptor)
		testcheck.ErrorIs(t, err, nil, "individually bounded method")
		admitted = append(admitted, method)
	}
	_, err = frame.NewCapability("records", admitted...)
	testcheck.ErrorIs(t, err, framevalue.ErrLimit, "composing methods bypassed the total budget")
	_, err = frame.AdmitCapability(frame.CapabilityDescriptor{Protocol: frame.CapabilityProtocol, Reference: "records", Methods: []frame.MethodDescriptor{first, second}})
	testcheck.ErrorIs(t, err, framevalue.ErrLimit, "combined descriptor")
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
	raw, err := jsonv2.Marshal(map[string]any{"$defs": defs, "$ref": "#/$defs/d" + strconv.Itoa(depth-1)})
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
	_, err := framevalue.AdmitSchema(referenceChain(limits.MaxReferenceDepth-1, false))
	testcheck.ErrorIs(t, err, nil, "exact reference depth")
	_, err = framevalue.AdmitSchema(referenceChain(limits.MaxReferenceDepth, false))
	testcheck.ErrorIs(t, err, framevalue.ErrLimit, "deep reference chain")
	_, err = framevalue.AdmitSchema(referenceChain(14, true))
	testcheck.ErrorIs(t, err, framevalue.ErrLimit, "exponential reference graph")
	refs := make([]any, limits.MaxReferences+1)
	for index := range refs {
		refs[index] = map[string]any{"$ref": "#/$defs/value"}
	}
	raw, err := jsonv2.Marshal(map[string]any{"$defs": map[string]any{"value": true}, "allOf": refs})
	testcheck.NoError(t, err)
	_, err = framevalue.AdmitSchema(raw)
	testcheck.ErrorIs(t, err, framevalue.ErrLimit, "reference count")
}

func parsedJSON(t testing.TB, raw string) framevalue.JSON {
	t.Helper()
	document, err := framevalue.ParseJSON([]byte(raw))
	testcheck.NoError(t, err)
	return document
}

func nestedObject(depth int) []byte {
	return []byte(strings.Repeat(`{"next":`, depth-1) + `{}` + strings.Repeat("}", depth-1))
}

func TestPortableRecursiveSchemaBoundsQueryOutputAndStreamBeforeValidation(t *testing.T) {
	shape := jsontext.Value(`{"type":"object","properties":{"next":{"$ref":"#"}},"additionalProperties":false}`)
	method, err := frame.AdmitMethod(frame.MethodDescriptor{Name: "tree/read", Kind: frame.Query, Target: "workspace", Input: shape, Output: shape, Stream: shape})
	testcheck.NoError(t, err)
	for _, depth := range []int{3, framevalue.PortableLimits().MaxJSONDepth, framevalue.PortableLimits().MaxJSONDepth + 1} {
		document := parsedJSON(t, string(nestedObject(depth)))
		for name, err := range map[string]error{"input": method.ValidateInput(document), "output": method.ValidateOutput(document), "chunk": method.ValidateChunk(document)} {
			if depth <= framevalue.PortableLimits().MaxJSONDepth && err != nil {
				t.Fatalf("%s depth %d: %v", name, depth, err)
			}
			if depth > framevalue.PortableLimits().MaxJSONDepth && !errors.Is(err, framevalue.ErrLimit) {
				t.Fatalf("%s excessive depth: %v", name, err)
			}
		}
	}
	branching, err := framevalue.AdmitSchema([]byte(`{"type":"object","allOf":[{"properties":{"next":{"$ref":"#"}}},{"properties":{"next":{"$ref":"#"}}}]}`))
	testcheck.NoError(t, err)
	testcheck.ErrorIs(t, branching.Validate(nestedObject(4)), nil, "bounded structural recursion")
	testcheck.ErrorIs(t, branching.Validate(nestedObject(40)), framevalue.ErrLimit, "recursive evaluation work")
}

func TestPortableNumericLimitsKeepWideEvidenceWithoutExpandingHostileExponents(t *testing.T) {
	limits := frame.CurrentPortableProfile().Limits
	numbers := []string{"-9223372036854775808", "18446744073709551615", "1.2300e-10", "1e" + strconv.Itoa(limits.MaxAbsExponent), strings.Repeat("9", limits.MaxNumberBytes)}
	method := testMethod("number/read", frame.Query)
	method.Output, method.Stream = []byte(`{"type":"number"}`), []byte(`{"type":"number"}`)
	contract, err := frame.AdmitMethod(method)
	testcheck.NoError(t, err)
	for _, raw := range numbers {
		number := parsedJSON(t, raw)
		if err := contract.ValidateOutput(number); err != nil {
			t.Fatalf("normal exact number %s: %v", raw[:min(len(raw), 32)], err)
		}
		testcheck.NoError(t, contract.ValidateChunk(number))
	}
	for _, raw := range []string{"1e1000000000", "1e-1000000000", "1e" + strconv.Itoa(limits.MaxAbsExponent+1), strings.Repeat("9", limits.MaxNumberBytes+1)} {
		input, number := parsedJSON(t, `{"revision":`+raw+`}`), parsedJSON(t, raw)
		for name, err := range map[string]error{"input": contract.ValidateInput(input), "output": contract.ValidateOutput(number), "stream": contract.ValidateChunk(number)} {
			if !errors.Is(err, framevalue.ErrLimit) {
				t.Fatalf("%s hostile number: %v", name, err)
			}
		}
		for _, keyword := range []string{"minimum", "maximum", "const"} {
			if _, err := framevalue.AdmitSchema(fmt.Appendf(nil, `{"%s":%s}`, keyword, raw)); !errors.Is(err, framevalue.ErrLimit) {
				t.Fatalf("schema %s hostile number: %v", keyword, err)
			}
		}
		_, err = framevalue.AdmitSchema([]byte(`{"enum":[` + raw + `]}`))
		testcheck.ErrorIs(t, err, framevalue.ErrLimit, "schema enum hostile number")
	}
}

func TestPortableValueBudgetsPreserveLargeConsumerPayloads(t *testing.T) {
	// This is the actual public embedding projection: a space and a batch of vectors.
	type embeddings struct {
		Space   string      `json:"space"`
		Vectors [][]float32 `json:"vectors"`
	}
	derived, err := jsonschema.For[embeddings]()
	testcheck.NoError(t, err)
	schema, err := framevalue.AdmitSchema(derived.JSON())
	testcheck.NoError(t, err)
	output := embeddings{Space: "captured-model", Vectors: make([][]float32, 64)}
	for index := range output.Vectors {
		output.Vectors[index] = make([]float32, 3072)
	}
	raw, err := jsonv2.Marshal(output)
	testcheck.NoError(t, err)
	testcheck.ErrorIs(t, schema.Validate(raw), nil, "64 x 3072 vector response")
	chat, err := framevalue.AdmitSchema([]byte(`{"type":"object","properties":{"messages":{"type":"array","items":{"type":"object","properties":{"role":{"enum":["user","assistant"]},"content":{"type":"string"}}}}},"required":["messages"]}`))
	testcheck.NoError(t, err)
	messages := make([]map[string]string, 128)
	for index := range messages {
		messages[index] = map[string]string{"role": "user", "content": strings.Repeat("x", 16*1024)}
	}
	raw, err = jsonv2.Marshal(map[string]any{"messages": messages})
	testcheck.NoError(t, err)
	if len(raw) <= framevalue.PortableLimits().MaxDescriptorBytes {
		t.Fatal("fixture must exercise payload bytes beyond the descriptor limit")
	}
	testcheck.ErrorIs(t, chat.Validate(raw), nil, "large caller-budgeted chat request")
}

func TestPortablePatternsHaveNoAuthorControlledBacktracking(t *testing.T) {
	for _, pattern := range []string{`\S`, `^[0-9a-fA-F]{40}$`, `^mem_[0-9a-f]{32}$`} {
		raw, _ := jsonv2.Marshal(map[string]string{"type": "string", "pattern": pattern})
		if _, err := framevalue.AdmitSchema(raw); err != nil {
			t.Fatalf("fixed pattern %q: %v", pattern, err)
		}
	}
	for _, pattern := range []string{`(a+)+$`, `a|aa`, `a*`, `a{1,100}`, `(a)\1`, `a{1000000000}`} {
		raw, _ := jsonv2.Marshal(map[string]string{"type": "string", "pattern": pattern})
		if _, err := framevalue.AdmitSchema(raw); err == nil {
			t.Fatalf("unbounded pattern admitted: %q", pattern)
		}
	}
}

func TestPortableEqualityWorkIncludesTextAndOnlyChargesRelevantSchemas(t *testing.T) {
	large := strings.Repeat("x", framevalue.PortableLimits().MaxEqualityWork/8)
	values := []any{"a" + large, "b" + large, "c" + large, "d" + large}
	raw, err := jsonv2.Marshal(map[string]any{"enum": values})
	testcheck.NoError(t, err)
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
		encoded, err := jsonv2.Marshal(map[string]any{"enum": repeated})
		testcheck.NoError(t, err)
		_, err = framevalue.AdmitSchema(encoded)
		if count == 3 && err != nil || count == 4 && !errors.Is(err, framevalue.ErrLimit) {
			t.Fatalf("repeated enum %d comparison budget: %v", count, err)
		}
	}
	unique, err := framevalue.AdmitSchema([]byte(`{"type":"array","uniqueItems":true}`))
	testcheck.NoError(t, err)
	ordinary, err := framevalue.AdmitSchema([]byte(`{"type":"array"}`))
	testcheck.NoError(t, err)
	keys := make([]any, len(values))
	for index := range keys {
		keys[index] = map[string]int{strconv.Itoa(index) + large: index}
	}
	numbers := []byte("[" + strings.Repeat(strings.Repeat("9", 512)+",", 63) + strings.Repeat("8", 512) + "]")
	for name, value := range map[string]any{"strings": values, "keys": keys} {
		raw, err := jsonv2.Marshal(value)
		testcheck.NoError(t, err)
		if err := ordinary.Validate(raw); err != nil {
			t.Fatalf("ordinary %s payload: %v", name, err)
		}
		if err := unique.Validate(raw); !errors.Is(err, framevalue.ErrLimit) || !strings.Contains(err.Error(), "equality work") {
			t.Fatalf("unique %s comparison budget: %v", name, err)
		}
	}
	testcheck.NoError(t, ordinary.Validate(numbers))
	if err := unique.Validate(numbers); !errors.Is(err, framevalue.ErrLimit) || !strings.Contains(err.Error(), "equality work") {
		t.Fatalf("number literal comparison budget: %v", err)
	}
	testcheck.ErrorIs(t, unique.Validate([]byte(`[1,2,3]`)), nil, "normal uniqueness predicate")
	if err := unique.Validate([]byte(`[1,1]`)); err == nil || errors.Is(err, framevalue.ErrLimit) {
		t.Fatalf("duplicate verdict must remain the schema engine's: %v", err)
	}
}

func TestSchemaSizeConstraintsUseExactNonnegativeIntegers(t *testing.T) {
	data, err := os.ReadFile("value/testdata/schema_sizes.json")
	testcheck.NoError(t, err)
	var samples []struct {
		Literal  string `json:"literal"`
		Admitted bool   `json:"admitted"`
	}
	testcheck.NoError(t, jsonv2.Unmarshal(data, &samples))
	for _, sample := range samples {
		for _, keyword := range []string{"minLength", "maxLength", "minItems", "maxItems", "minProperties", "maxProperties"} {
			_, err := framevalue.AdmitSchema([]byte(fmt.Sprintf("{%q:%s}", keyword, sample.Literal)))
			if (err == nil) != sample.Admitted {
				t.Errorf("%s %s admission: %v", keyword, sample.Literal, err)
			}
		}
	}
}

func BenchmarkComposeCapability(b *testing.B) {
	method, err := frame.NewMethod[string, string](frame.MethodConfig{Name: "read", Kind: frame.Query})
	testcheck.NoError(b, err)
	for b.Loop() {
		contract, err := frame.NewCapability("records", method)
		testcheck.NoError(b, err)
		if _, ok := contract.Method("read"); !ok {
			b.Fatal("missing method")
		}
	}
}

func TestServiceRetainsItsAdmittedMethod(t *testing.T) {
	method, err := frame.NewMethod[string, string](frame.MethodConfig{Name: "read", Kind: frame.Query})
	testcheck.NoError(t, err)
	methods := []frame.Method{method}
	contract, err := frame.NewCapability("records", methods...)
	testcheck.NoError(t, err)
	implementation := method.Handle(func(_ context.Context, invocation frame.Invocation) (framevalue.JSON, error) {
		return invocation.Input(), nil
	})
	service, err := frame.Implement(contract, implementation)
	testcheck.NoError(t, err)
	replacement, err := frame.NewMethod[int, int](frame.MethodConfig{Name: "read", Kind: frame.Query})
	testcheck.NoError(t, err)
	methods[0] = replacement
	projection := implementation.Method().Descriptor()
	projection.Input[0] = '!'
	retained, ok := contract.Method(method.Name())
	if !ok || retained.Identity() != method.Identity() {
		t.Fatal("caller replaced the admitted contract")
	}
	original, err := framevalue.EncodeJSON("content")
	testcheck.NoError(t, err)
	read, err := frame.NewQueryInvocation(method.Name(), original)
	testcheck.NoError(t, err)
	result, err := service.Invoke(t.Context(), read)
	if err != nil || result != original {
		t.Fatalf("original invocation changed: %v, %v", result, err)
	}
	input, err := framevalue.EncodeJSON(42)
	testcheck.NoError(t, err)
	query, err := frame.NewQueryInvocation("read", input)
	testcheck.NoError(t, err)
	_, err = service.Invoke(t.Context(), query)
	testcheck.ErrorIs(t, err, frame.ErrContractMismatch, "service accepted input outside its declared schema")
}
