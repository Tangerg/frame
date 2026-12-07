package frame_test

import (
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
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

func testCapability(t *testing.T, methods ...frame.MethodDescriptor) *frame.Capability {
	t.Helper()
	contract, err := frame.NewCapability("acme/records", methods...)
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
	*handles[0] = *write
	handles[1] = nil
	if original, ok := contract.Method(read.Name()); !ok || original.Identity() != read.Identity() || contract.Methods()[1] == nil {
		t.Fatal("replacing an enumerated handle changed the admitted contract")
	}
	prose := write.Descriptor()
	prose.Description = "Revised prose."
	if testCapability(t, read.Descriptor(), prose).Identity() != contract.Identity() {
		t.Fatal("method order or prose changed callable identity")
	}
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
	if _, err := frame.ParseCapability(data); err == nil {
		t.Fatal("unknown declaration member admitted")
	}
}

func TestCapabilityOwnsTheMethodBehindItsIdentity(t *testing.T) {
	method, err := frame.NewMethod[string, string](frame.MethodConfig{Name: "read", Kind: frame.Query})
	testcheck.NoError(t, err)
	capability, err := frame.NewCapability("test.capture", method.Descriptor())
	testcheck.NoError(t, err)
	identity := capability.Identity()
	borrowed, ok := capability.Method(method.Name())
	if !ok {
		t.Fatal("admitted method is missing")
	}
	replacement, err := frame.NewMethod[int, bool](frame.MethodConfig{Name: "read", Kind: frame.Command})
	testcheck.NoError(t, err)
	*borrowed = *replacement
	retained, ok := capability.Method(method.Name())
	if !ok || retained.Identity() != method.Identity() || capability.Identity() != identity {
		t.Fatal("method projection replaced the semantics behind the published identity")
	}
	input, err := framevalue.EncodeJSON("content")
	testcheck.NoError(t, err)
	invocation, err := frame.NewQueryInvocation(method.Name(), input)
	testcheck.NoError(t, err)
	if err := retained.ValidateInvocation(invocation); err != nil {
		t.Fatalf("original invocation was rejected after replacing a projection: %v", err)
	}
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
	if method.Identity() != original {
		t.Fatal("mutable projection changed identity")
	}
	for _, raw := range []string{`{}`, `{"revision":null}`, `{"revision":"one"}`, `{"revision":1,"extra":true}`} {
		input, err := framevalue.ParseJSON([]byte(raw))
		testcheck.NoError(t, err)
		if err := method.ValidateInput(input); err == nil {
			t.Fatalf("invalid input admitted: %s", raw)
		}
	}
	if err := method.ValidateInput(framevalue.JSON{}); err == nil {
		t.Fatal("unadmitted input accepted")
	}
	input, err := framevalue.ParseJSON([]byte(`{"revision":9007199254740993}`))
	testcheck.NoError(t, err)
	testcheck.NoError(t, method.ValidateInput(input))
	if string(input.Bytes()) != `{"revision":9007199254740993}` {
		t.Fatal("structural admission changed received number")
	}
	testcheck.NoError(t, method.ValidateOutput([]byte(`"value"`)))
	for _, raw := range []string{`null`, `7`, `{}`, `"unfinished`} {
		if err := method.ValidateOutput([]byte(raw)); err == nil {
			t.Fatalf("invalid output admitted: %s", raw)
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
				testcheck.Check(t, method.ValidateOutput([]byte(`"value"`)))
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
			if _, err := frame.AdmitMethod(descriptor); err == nil {
				t.Fatal("invalid local metadata admitted")
			}
		})
	}
}

func TestBooleanOutputContractRejectsIntegerEvidence(t *testing.T) {
	descriptor := testMethod("acme/read", frame.Query)
	descriptor.Output = []byte(`{"type":"boolean"}`)
	method, err := frame.AdmitMethod(descriptor)
	testcheck.NoError(t, err)
	testcheck.NoError(t, method.ValidateOutput([]byte(`true`)))
	for _, value := range []string{`1`, `18446744073709551615`, `-9223372036854775808`} {
		if err := method.ValidateOutput([]byte(value)); err == nil {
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
	if err != nil || method.ValidateInvocation(command) != nil {
		t.Fatalf("command admission: %v", err)
	}
	if command.CommandID() != identity || command.Input() != input || command.Kind() != frame.Command {
		t.Fatal("command projection changed its original evidence")
	}
	query, err := frame.NewQueryInvocation(method.Name(), input)
	testcheck.NoError(t, err)
	if err := method.ValidateInvocation(query); err == nil {
		t.Fatal("query invocation admitted for a command")
	}
	if err := method.ValidateInvocation(frame.Invocation{}); err == nil {
		t.Fatal("zero invocation admitted")
	}
}

func TestInvocationConstructorsRejectInvalidEvidenceAndCountUnicodeCharacters(t *testing.T) {
	input, err := framevalue.EncodeJSON("input")
	testcheck.NoError(t, err)
	maximum := frame.MaxCommandIDCharacters
	for _, id := range []string{"", strings.Repeat("x", maximum+1), strings.Repeat("界", maximum+1), string([]byte{0xff})} {
		if _, err := frame.NewCommandInvocation(id, "write", input); err == nil {
			t.Fatal("invalid command identity admitted")
		}
	}
	for _, id := range []string{strings.Repeat("x", maximum), strings.Repeat("界", maximum), strings.Repeat("𐀀", maximum)} {
		invocation, err := frame.NewCommandInvocation(id, "write", input)
		if err != nil || invocation.CommandID() != id {
			t.Fatalf("valid Unicode identity rejected or changed: %v", err)
		}
	}
	for _, member := range []string{"", "contains space", string([]byte{0xff})} {
		if _, err := frame.NewQueryInvocation(member, input); err == nil {
			t.Fatal("invalid member admitted")
		}
	}
	if _, err := frame.NewQueryInvocation("read", framevalue.JSON{}); err == nil {
		t.Fatal("invalid input admitted")
	}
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
}

func TestContextErrorWithoutCustomCauseIsTheCategoryAlone(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := frame.ContextError(ctx); err != context.Canceled {
		t.Fatalf("cancellation without a cause was rewrapped: %#v", err)
	}
}

func TestGeneratedRuntimeProfileMatchesOwner(t *testing.T) {
	data, err := os.ReadFile("../typescript/src/node/profile.generated.json")
	testcheck.NoError(t, err)
	var generated frame.PortableProfile
	testcheck.NoError(t, json.Unmarshal(data, &generated))
	if !reflect.DeepEqual(generated, frame.CurrentPortableProfile()) {
		t.Fatal("runtime profile projection is stale; run go generate ./scripts")
	}
}

func testContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	return ctx
}
