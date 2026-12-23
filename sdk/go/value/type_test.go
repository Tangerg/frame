package value

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/scope/jsonschema"
)

type recursiveEmbedding struct{ *recursiveEmbedding }

type namedByte uint8

//nolint:unused // ValidateType is tested by reflection on an embedded scalar no code reads.
type (
	anonymousScalar string
	scalarEmbedding struct{ anonymousScalar }
)
type recursivePointer *recursivePointer
type mutualPointerLeft *mutualPointerRight
type mutualPointerRight *mutualPointerLeft
type recursiveSlice []recursiveSlice
type recursiveMap map[string]recursiveMap

type RecursiveValue struct {
	Name     string           `json:"name"`
	Children []RecursiveValue `json:"children,omitempty"`
}

type textEncoderOnly struct {
	Value string `json:"value"`
}

func (v *textEncoderOnly) MarshalText() ([]byte, error) { return []byte(v.Value), nil }

type textAppenderOnly textEncoderOnly

func (v textAppenderOnly) AppendText(dst []byte) ([]byte, error) { return append(dst, v.Value...), nil }

type jsonEncoderOnly textEncoderOnly

func (v jsonEncoderOnly) MarshalJSON() ([]byte, error) { return jsonv2.Marshal(v.Value) }

type jsonStreamEncoderOnly textEncoderOnly

func (v jsonStreamEncoderOnly) MarshalJSONTo(encoder *jsontext.Encoder) error {
	return encoder.WriteToken(jsontext.String(v.Value))
}

func TestTypeAdmissionRefusesUndecodableDeclarations(t *testing.T) {
	// The vet structtag check refuses a declared struct with a duplicate JSON
	// name.
	duplicate := reflect.StructOf([]reflect.StructField{
		{Name: "First", Type: reflect.TypeFor[string](), Tag: `json:"id"`},
		{Name: "Second", Type: reflect.TypeFor[string](), Tag: `json:"id"`},
	})
	nested := reflect.StructOf([]reflect.StructField{{Name: "Child", Type: duplicate, Tag: `json:"child"`}})
	for name, typ := range map[string]reflect.Type{
		"missing type":        nil,
		"duplicate names":     duplicate,
		"invalid nested":      nested,
		"recursive embedding": reflect.TypeFor[recursiveEmbedding](),
		"anonymous scalar":    reflect.TypeFor[scalarEmbedding](),
		"non-string keys":     reflect.TypeFor[map[int]string](),
		"named byte elements": reflect.TypeFor[[]namedByte](),
		"unbound interface":   reflect.TypeFor[error](),
	} {
		t.Run(name, func(t *testing.T) {
			if err := ValidateType(typ); err == nil {
				t.Fatalf("admitted %v", typ)
			}
		})
	}
	testcheck.ErrorIs(t, ValidateType(reflect.TypeFor[RecursiveValue]()), nil, "structural recursion refused")
}

func TestDecodeValuePublishesOnlyCompleteValues(t *testing.T) {
	type input struct {
		Name string    `json:"name"`
		IDs  []string  `json:"ids"`
		At   time.Time `json:"at,omitzero"`
	}
	for _, raw := range []string{
		`{"name":"changed"}`,
		`{"name":"changed","ids":null}`,
		`{"name":"changed","ids":[1]}`,
		`{"name":"changed","ids":[],"unexpected":true}`,
		`{"name":"changed","ids":[],"at":"refused by its codec"}`,
	} {
		value := input{Name: "original", IDs: []string{"preserved"}}
		if err := DecodeValue(jsontext.Value(raw), &value, "params"); err == nil {
			t.Fatalf("admitted %s", raw)
		}
		if !reflect.DeepEqual(value, input{Name: "original", IDs: []string{"preserved"}}) {
			t.Fatalf("refused input changed its destination: %#v", value)
		}
	}
	var value input
	if err := DecodeValue(jsontext.Value(`{"name":"accepted","ids":[]}`), &value, "params"); err != nil || value.Name != "accepted" || value.IDs == nil {
		t.Fatalf("complete value = %#v, %v", value, err)
	}
}

func TestDecodeValueAddressesTheRefusedMember(t *testing.T) {
	type leaf struct {
		Count int8              `json:"count"`
		Attrs map[string]string `json:"attrs,omitzero"`
	}
	type document struct {
		Items []leaf  `json:"items"`
		Pair  [2]bool `json:"pair"`
		Flat  string  `json:"items[0].count,omitzero"`
	}
	for raw, field := range map[string]jsontext.Pointer{
		`false`:                  "",
		`{"": 1}`:                "/",
		`{"items[0].count": 42}`: "/items[0].count",
		`{"items":[{"count":1,"attrs":{"a/b~c":true}}]}`:                    "/items/0/attrs/a~1b~0c",
		`{"pair":[false,true,{}]}`:                                          "/pair",
		`{"items":[{"count":1},{}]}`:                                        "/items/1/count",
		`{"items":[{"count":1},[]]}`:                                        "/items/1",
		`{"items":[{"count":1},{"count":128}],"pair":[true,false]}`:         "/items/1/count",
		`{"items":[{"count":1,"attrs":{"a.b":2}}],"pair":[true,false]}`:     "/items/0/attrs/a.b",
		`{"items":[{}],"pair":[true,false]}`:                                "/items/0/count",
		`{"items":[],"pair":[true]}`:                                        "/pair",
		`{"items":[{"count":1.5}],"pair":[true,false],"extra":null}`:        "/items/0/count",
		`{"items":[{"count":1,"extra":true}],"pair":[true,false,false]}`:    "/items/0/extra",
		`{"items":[{"count":1,"attrs":null}],"pair":[true,false],"x":true}`: "/items/0/attrs",
	} {
		var decoded document
		shape, ok := errors.AsType[*ShapeError](DecodeValue(jsontext.Value(raw), &decoded, "document"))
		if !ok || shape.JSONPointer != field {
			t.Errorf("%s refused at %+v, want field %q", raw, shape, field)
		}
	}
	var decoded document
	_, ok := errors.AsType[*ShapeError](DecodeValue(jsontext.Value(`{"items":[],"pair":[true,false]} {}`), &decoded, "document"))
	testcheck.Equal(t, ok, false, "a trailing document is a syntax refusal, not a member's shape")
	testcheck.Error(t, DecodeValue(jsontext.Value(`{"items":[],"pair":[true,false]} {}`), &decoded, "document"), "trailing document admitted")
}

func TestDecodeValueRefusesInvalidDestinationsWithoutPanicking(t *testing.T) {
	for _, target := range []any{nil, 7, (*string)(nil)} {
		if err := DecodeValue(jsontext.Value(`null`), target, "params"); err == nil {
			t.Fatalf("admitted destination %T", target)
		}
	}
}

func TestOpaqueValueOwnsNullSemantics(t *testing.T) {
	var value JSON
	if err := DecodeValue(jsontext.Value(`null`), &value, "payload"); err != nil || value.String() != "null" {
		t.Fatalf("opaque null = %s, %v", value.String(), err)
	}
	var typed string
	testcheck.Error(t, DecodeValue(jsontext.Value(`null`), &typed, "name"), "typed null admitted")
}

func TestTypeAdmissionRejectsPointerCyclesBeforeDecoding(t *testing.T) {
	for _, target := range []any{
		new(recursivePointer),
		new(mutualPointerLeft),
		new(struct {
			Pointer recursivePointer `json:"pointer"`
		}),
	} {
		typeOf := reflect.TypeOf(target).Elem()
		if err := ValidateType(typeOf); err == nil {
			t.Fatalf("admitted pointer cycle %v", typeOf)
		}
		if err := DecodeValue(jsontext.Value(`null`), target, "payload"); err == nil {
			t.Fatalf("decoded pointer cycle %v", typeOf)
		}
	}
}

func TestFieldProjectionsRefusePointerCycles(t *testing.T) {
	typeOf := reflect.TypeFor[struct {
		Pointer recursivePointer `json:"pointer"`
	}]()
	for _, projection := range []struct {
		name string
		walk func()
	}{
		{name: "fields", walk: func() { Fields(typeOf) }},
	} {
		t.Run(projection.name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Fatal("invalid declaration entered field projection")
				}
			}()
			projection.walk()
		})
	}
}

func TestDecodeValuePreservesStructuralRecursion(t *testing.T) {
	for _, value := range []struct {
		target any
		raw    string
	}{
		{target: new(RecursiveValue), raw: `{"name":"parent","children":[{"name":"child"}]}`},
		{target: new(recursiveSlice), raw: `[[]]`},
		{target: new(recursiveMap), raw: `{"child":{}}`},
	} {
		if err := DecodeValue(jsontext.Value(value.raw), value.target, "payload"); err != nil {
			t.Fatalf("valid recursive value %T refused: %v", value.target, err)
		}
	}
}

func TestTypeAdmissionMatchesAnonymousFieldEncoding(t *testing.T) {
	for _, tag := range []reflect.StructTag{`json:","`, `json:",omitempty"`, `json:",omitzero"`} {
		typeOf := reflect.StructOf([]reflect.StructField{{
			Name: "RecursiveValue", Type: reflect.TypeFor[RecursiveValue](), Anonymous: true, Tag: tag,
		}})
		if err := jsonv2.Unmarshal([]byte(`{}`), reflect.New(typeOf).Interface()); err == nil {
			t.Fatalf("standard decoder admitted invalid embedded tag %s", tag)
		}
		if err := ValidateType(typeOf); err == nil {
			t.Fatalf("admitted invalid embedded options %s", tag)
		}
	}
	for _, declaration := range []struct {
		tag reflect.StructTag
		raw string
	}{
		{raw: `{"name":"flattened"}`},
		{tag: `json:""`, raw: `{"name":"flattened"}`},
		{tag: `json:"nested,omitempty"`, raw: `{"nested":{"name":"named"}}`},
	} {
		typeOf := reflect.StructOf([]reflect.StructField{{
			Name: "RecursiveValue", Type: reflect.TypeFor[RecursiveValue](), Anonymous: true, Tag: declaration.tag,
		}})
		value := reflect.New(typeOf)
		if err := DecodeValue(jsontext.Value(declaration.raw), value.Interface(), "payload"); err != nil {
			t.Fatalf("valid field encoding %s refused: %v", declaration.tag, err)
		}
		if value.Elem().Field(0).FieldByName("Name").String() == "" {
			t.Fatalf("field encoding %s lost its value", declaration.tag)
		}
	}
}

func TestTypeAdmissionRejectsMalformedStandardFieldTags(t *testing.T) {
	for _, declaration := range []struct {
		name string
		tag  string
	}{
		{name: "comma only", tag: ","},
		{name: "empty options", tag: ",,"},
		{name: "trailing name delimiter", tag: "value,"},
		{name: "trailing dash delimiter", tag: "-,"},
		{name: "leading empty option", tag: "value,,omitempty"},
		{name: "trailing option delimiter", tag: "value,omitempty,"},
		{name: "interior empty option", tag: "value,omitzero,,omitempty"},
		{name: "duplicate omitempty", tag: "value,omitempty,omitempty"},
		{name: "duplicate omitzero", tag: "value,omitzero,omitzero"},
		{name: "separated duplicate", tag: "value,omitempty,omitzero,omitempty"},
		{name: "quoted name", tag: "'value'"},
		{name: "single quote in name", tag: "val'ue"},
		{name: "double quote in name", tag: "val\"ue"},
		{name: "backslash in name", tag: "val\\ue"},
		{name: "backtick in name", tag: "val`ue"},
		{name: "invalid name UTF-8", tag: "value\xff"},
	} {
		t.Run(declaration.name, func(t *testing.T) {
			typeOf := reflect.StructOf([]reflect.StructField{{
				Name: "Value", Type: reflect.TypeFor[string](), Tag: reflect.StructTag("json:" + strconv.Quote(declaration.tag)),
			}})
			if err := jsonv2.Unmarshal([]byte(`{}`), reflect.New(typeOf).Interface()); err == nil {
				t.Fatalf("standard decoder admitted malformed tag %q", declaration.tag)
			}
			if err := ValidateType(typeOf); err == nil {
				t.Fatalf("admitted malformed tag %q", declaration.tag)
			}
		})
	}
}

func TestFieldProjectionMatchesStandardEncoding(t *testing.T) {
	for _, declaration := range []struct {
		name     string
		tag      reflect.StructTag
		wireName string
		optional bool
	}{
		{name: "absent tag", wireName: "Value"},
		{name: "empty tag", tag: `json:""`, wireName: "Value"},
		{name: "plain name", tag: `json:"value"`, wireName: "value"},
		{name: "default omitempty", tag: `json:",omitempty"`, wireName: "Value", optional: true},
		{name: "default omitzero", tag: `json:",omitzero"`, wireName: "Value", optional: true},
		{name: "both omissions", tag: `json:"value,omitempty,omitzero"`, wireName: "value", optional: true},
		{name: "reversed omissions", tag: `json:"value,omitzero,omitempty"`, wireName: "value", optional: true},
		{name: "named dash", tag: `json:"-,omitempty"`, wireName: "-", optional: true},
		{name: "hyphen", tag: `json:"job-id"`, wireName: "job-id"},
		{name: "digits", tag: `json:"0123456789"`, wireName: "0123456789"},
		{name: "spaces", tag: `json:" a b "`, wireName: " a b "},
		{name: "unicode", tag: `json:"世界"`, wireName: "世界"},
		{name: "punctuation", tag: `json:"!#$%&()*+-./:;<=>?@[]^_{|}~ "`, wireName: "!#$%&()*+-./:;<=>?@[]^_{|}~ "},
		{name: "bell", tag: `json:"\a"`, wireName: "\a"},
		{name: "non-printing unicode", tag: `json:"\U0001d173"`, wireName: "\U0001d173"},
	} {
		t.Run(declaration.name, func(t *testing.T) {
			typeOf := reflect.StructOf([]reflect.StructField{{
				Name: "Value", Type: reflect.TypeFor[string](), Tag: declaration.tag,
			}})
			original := reflect.New(typeOf)
			original.Elem().Field(0).SetString("kept")
			encoded, err := jsonv2.Marshal(original.Interface())
			if err != nil {
				t.Fatalf("standard encoder rejected valid tag %s: %v", declaration.tag, err)
			}
			var object map[string]string
			testcheck.NoError(t, jsonv2.Unmarshal(encoded, &object))
			if len(object) != 1 || object[declaration.wireName] != "kept" {
				t.Fatalf("standard field name differs: %s", encoded)
			}
			testcheck.ErrorIs(t, ValidateType(typeOf), nil, "valid tag refused")
			fields := Fields(typeOf)
			if len(fields) != 1 || fields[0].Name != declaration.wireName || fields[0].Optional != declaration.optional {
				t.Fatalf("projection = %#v, want name %q, optional %v", fields, declaration.wireName, declaration.optional)
			}
			decoded := reflect.New(typeOf)
			testcheck.ErrorIs(t, DecodeValue(jsontext.Value(encoded), decoded.Interface(), "payload"), nil, "standard frame refused")
			testcheck.Equal(t, decoded.Elem().Field(0).String(), "kept", "decoded field lost its value")
		})
	}
}

func TestTypeAdmissionKeepsUnsupportedFieldOptionsClosed(t *testing.T) {
	typeOf := reflect.StructOf([]reflect.StructField{{
		Name: "Value", Type: reflect.TypeFor[string](), Tag: `json:"value,futureOption"`,
	}})
	testcheck.ErrorIs(t, jsonv2.Unmarshal([]byte(`{}`), reflect.New(typeOf).Interface()), nil, "standard decoder no longer ignores this unknown option")
	testcheck.Error(t, ValidateType(typeOf), "unsupported projection option was admitted")
}

func TestDecodeValueHonorsCustomScalarDecoders(t *testing.T) {
	expected := Hash([]byte("custom scalar"))
	var digest Digest
	if err := DecodeValue(jsontext.Value(strconv.Quote(expected.String())), &digest, "digest"); err != nil || digest != expected {
		t.Fatalf("text decoder = %v, %v", digest, err)
	}
	if err := DecodeValue(jsontext.Value(`null`), &digest, "digest"); err == nil || digest != expected {
		t.Fatalf("typed null changed the text value: %v, %v", digest, err)
	}
}

func TestTypeAdmissionRefusesEmbeddedCustomEncoders(t *testing.T) {
	for _, embedded := range []reflect.Type{
		reflect.TypeFor[struct{ textEncoderOnly }](),
		reflect.TypeFor[struct{ textAppenderOnly }](),
		reflect.TypeFor[struct{ jsonEncoderOnly }](),
		reflect.TypeFor[struct{ jsonStreamEncoderOnly }](),
	} {
		t.Run(embedded.Field(0).Type.Name(), func(t *testing.T) {
			testcheck.Error(t, jsonv2.Unmarshal([]byte(`{"value":"kept"}`), reflect.New(embedded).Interface()), "standard decoder admitted an embedded custom encoder")
			testcheck.Error(t, ValidateType(embedded), "admitted an embedded custom encoder")
			named := reflect.StructOf([]reflect.StructField{{
				Name: "Encoded", Type: embedded.Field(0).Type, Tag: `json:"encoded"`,
			}})
			value := reflect.New(named)
			testcheck.Error(t, DecodeValue(jsontext.Value(`{"encoded":{"value":"kept"}}`), value.Interface(), "payload"), "one-sided custom encoding acquired an implicit decoding contract")
		})
	}
}

type publishedRow struct {
	Text string `json:"text"`
}

func TestPublishedGoSchemaKeepsScopeDefinitionIdentity(t *testing.T) {
	raw, err := SchemaFor[[]publishedRow]()
	testcheck.NoError(t, err)
	model, err := jsonschema.For[[]publishedRow]()
	testcheck.NoError(t, err)
	if !bytes.Equal(raw, model.JSON()) {
		t.Fatal("type projection rewrote the published schema")
	}
}

func BenchmarkProjectStringEnums(b *testing.B) {
	for _, fields := range []int{64, 256, 1024} {
		b.Run(fmt.Sprint(fields), func(b *testing.B) {
			var raw strings.Builder
			raw.WriteString(`{"type":"object","properties":{`)
			for index := range fields {
				if index != 0 {
					raw.WriteByte(',')
				}
				fmt.Fprintf(&raw, `"field%d":{"type":"string","enum":["approved","denied"],"pattern":"^approved$"}`, index)
			}
			raw.WriteString(`}}`)
			encoded := []byte(raw.String())
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				projections, err := ProjectStringEnums(encoded)
				if err != nil || len(projections) != fields {
					b.Fatalf("projected %d fields: %v", len(projections), err)
				}
			}
		})
	}
}

func TestStringEnumProjectionKeepsTheOriginalSchemaScope(t *testing.T) {
	raw := []byte(`{
		"$defs":{
			"decision/type":{"type":"string","enum":["approved","denied"]},
			"unused":{"type":"string","enum":["2026-11-12","invalid"],"format":"date"}
		},
		"type":"object",
		"properties":{
			"state/name%":{"type":"string","$ref":"#/$defs/decision~1type","not":{"const":"denied"}},
			"impossible":{"type":"string","enum":["denied"],"not":{"const":"denied"}},
			"open":{"type":"string","anyOf":[{"const":"approved"},{"type":"string"}]},
			"union":{"type":"string","anyOf":[{"const":"approved"},{"const":"denied"},{"type":"number"}]},
			"exclusive":{"type":"string","oneOf":[{"enum":["approved","denied"]},{"const":"denied"}]}
		}
	}`)
	projections, err := ProjectStringEnums(raw)
	testcheck.NoError(t, err)
	want := []StringEnumeration{
		{Pointer: "/$defs/decision~1type", Values: []string{"approved", "denied"}},
		{Pointer: "/$defs/unused", Values: []string{"2026-11-12"}},
		{Pointer: "/properties/exclusive", Values: []string{"approved"}},
		{Pointer: "/properties/impossible", Values: []string{}},
		{Pointer: "/properties/state~1name%", Values: []string{"approved"}},
		{Pointer: "/properties/union", Values: []string{"approved", "denied"}},
	}
	if !slices.EqualFunc(projections, want, func(left, right StringEnumeration) bool {
		return left.Pointer == right.Pointer && slices.Equal(left.Values, right.Values) && (left.Values == nil) == (right.Values == nil)
	}) {
		t.Fatalf("enum projections = %#v, want %#v", projections, want)
	}
}

func TestStringEnumProjectionKeepsTheOriginalDocumentBudget(t *testing.T) {
	raw := []byte(`{"type":"string","enum":["approved"],"description":"` + strings.Repeat("x", PortableLimits().MaxDescriptorBytes-128) + `"}`)
	_, err := AdmitSchema(raw)
	testcheck.NoError(t, err)
	projections, err := ProjectStringEnums(raw)
	if err != nil || len(projections) != 1 || !slices.Equal(projections[0].Values, []string{"approved"}) {
		t.Fatalf("admitted document was refused during projection: %#v, %v", projections, err)
	}
}

func TestStringEnumProjectionRefusesInvalidDocuments(t *testing.T) {
	for _, raw := range []string{`{"type":"invalid"}`, `{"type":"string","format":"invented"}`, `{"$ref":"#"}`, `{"type":"string","enum":[]}`, `{"type":"string","pattern":"("}`} {
		if _, err := ProjectStringEnums([]byte(raw)); err == nil {
			t.Errorf("invalid schema produced a projection: %s", raw)
		}
	}
}

func FuzzStringEnumProjectionAgreesWithSchema(f *testing.F) {
	for _, raw := range []string{
		`{"type":"string","enum":["approved","denied"],"pattern":"^approved$"}`,
		`{"type":"string","enum":["approved","denied"],"oneOf":[{"const":"approved"},{"const":"denied"}]}`,
		`{"type":"string","allOf":[{"enum":["approved","denied"]},{"not":{"const":"denied"}}]}`,
		`{"type":"string","anyOf":[{"const":"approved"},{"type":"string"}]}`,
		`{"$defs":{"value":{"type":"string","enum":["approved"]}},"type":"string","$ref":"#/$defs/value"}`,
		`{"type":"string","enum":["approved"],"if":{"const":"approved"},"then":false}`,
		`{"type":"string","enum":[""]}`,
		`{"type":["string","null"]}`,
	} {
		f.Add([]byte(raw))
	}
	f.Fuzz(func(t *testing.T, raw []byte) {
		schema, schemaErr := AdmitSchema(raw)
		projections, err := ProjectStringEnums(raw)
		if schemaErr != nil {
			testcheck.Error(t, err, "invalid schema produced an enum projection")
			return
		}
		if errors.Is(err, ErrLimit) {
			return
		}
		testcheck.NoError(t, err)
		for _, projection := range projections {
			if projection.Pointer != "" {
				continue
			}
			for _, member := range append(slices.Clone(projection.Values), "", "approved", "denied", "invented", "2026-11-12") {
				encoded, err := json.Marshal(member)
				testcheck.NoError(t, err)
				admission := schema.Validate(encoded)
				if errors.Is(admission, ErrLimit) {
					continue
				}
				if (admission == nil) != slices.Contains(projection.Values, member) {
					t.Fatalf("projected enum disagrees with schema for %q: %#v", member, projection)
				}
			}
		}
	})
}

func TestObjectRepresentationCannotChangeRequestIdentity(t *testing.T) {
	typed := struct {
		Z string         `json:"z"`
		A map[string]int `json:"a"`
	}{"same", map[string]int{"b": 2, "a": 1}}
	a, err := EncodeJSON(typed)
	testcheck.NoError(t, err)
	b, err := EncodeJSON(map[string]any{"a": map[string]int{"a": 1, "b": 2}, "z": "same"})
	testcheck.NoError(t, err)
	const spelling = ` { "z":"\u0073ame", "a": {"b":2,"a":1} } `
	input := []byte(spelling)
	c, err := ParseJSON(input)
	testcheck.NoError(t, err)
	if string(input) != spelling {
		t.Fatalf("parsing rewrote the caller's input: %s", input)
	}
	clear(input)
	if a != b || a != c || a.Digest() != c.Digest() {
		t.Fatalf("equivalent inputs changed identity: %s, %s, %s", a.String(), b.String(), c.String())
	}
	raw := a.Bytes()
	raw[0] = 'x'
	testcheck.Equal(t, a.String(), `{"a":{"a":1,"b":2},"z":"same"}`, "mutable projection changed admitted input")
}

func TestNumericLexemesAndArrayOrderRemainExact(t *testing.T) {
	values := []string{`{"n":9007199254740992}`, `{"n":9007199254740993}`, `{"n":1}`, `{"n":1.0}`, `{"n":1e0}`, `{"n":-0}`, `{"n":0}`, `[1,2]`, `[2,1]`}
	seen := map[Digest]bool{}
	for _, value := range values {
		input, err := ParseJSON([]byte(value))
		testcheck.NoError(t, err)
		encoded, err := jsonv2.Marshal(input)
		if err != nil || string(encoded) != value || seen[input.Digest()] {
			t.Fatalf("exact input collapsed or changed: %s, %s, %v", value, encoded, err)
		}
		seen[input.Digest()] = true
		var restored JSON
		if err := jsonv2.Unmarshal(encoded, &restored); err != nil || restored != input {
			t.Fatalf("round trip = %s, %v", restored.String(), err)
		}
	}
}

func TestInvalidOrMissingInputCannotAcquireIdentity(t *testing.T) {
	for _, value := range []string{"", `{`, `{"a":1,"a":2}`, string([]byte{'"', 0xff, '"'}), `1 2`} {
		if _, err := ParseJSON([]byte(value)); err == nil {
			t.Fatalf("invalid JSON admitted: %q", value)
		}
	}
	var input JSON
	if input.Validate() == nil || !input.Digest().IsZero() {
		t.Fatal("missing input validated")
	}
	_, err := jsonv2.Marshal(input)
	testcheck.Error(t, err, "missing input encoded")
	_, err = EncodeJSON(jsontext.Value(`{"a":1,"a":2}`))
	testcheck.Error(t, err, "duplicate raw members admitted")
}

func TestDecodeAppliesTheCodecPolicyOfAdmittedValues(t *testing.T) {
	type input struct {
		ID    uint64 `json:"id"`
		Label string `json:"label,omitzero"`
	}
	admitted, err := ParseJSON([]byte(`{"id":18446744073709551615}`))
	testcheck.NoError(t, err)
	var decoded input
	if err := admitted.Decode(&decoded); err != nil || decoded.ID != 18446744073709551615 {
		t.Fatalf("exact machine integer: %+v %v", decoded, err)
	}
	for _, document := range []string{`{"id":1,"extra":true}`, `{"label":"missing id"}`, `{"id":1.5}`} {
		value, err := ParseJSON([]byte(document))
		testcheck.NoError(t, err)
		previous := decoded
		if err := value.Decode(&decoded); err == nil || decoded != previous {
			t.Errorf("%s decoded or changed its destination: %+v %v", document, decoded, err)
		}
	}
	testcheck.Error(t, (JSON{}).Decode(&decoded), "absent JSON decoded")
}

func FuzzParseJSONIdentityIsStable(f *testing.F) {
	for _, seed := range []string{
		"null", "0", "-0", "1e999999", "[1,2.0,\"x\"]", ` { "b" : 1 , "a" : [ ] } `,
		`{"a":1,"a":2}`, `"\ud800"`, `"é"`, "[", `{"a":{"c":1,"b":2}}`, "\"\xff\"",
	} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		parsed, err := ParseJSON(data)
		if err != nil {
			return
		}
		again, err := ParseJSON([]byte(parsed.String()))
		if err != nil {
			t.Fatalf("admitted document %q does not admit again: %v", parsed, err)
		}
		if again.String() != parsed.String() || again.Digest() != parsed.Digest() {
			t.Fatalf("identity changed on re-admission: %q became %q", parsed, again)
		}
	})
}

func FuzzAdmitSchemaIsDeterministic(f *testing.F) {
	for _, seed := range []string{
		"{}", "true", `{"type":"object","properties":{"at":{"type":"string","format":"date-time"}},"required":["at"]}`,
		`{"$ref":"#"}`, `{"pattern":"("}`, `{"minimum":1e400}`, `{"type":"array","uniqueItems":true,"items":{"type":"integer"}}`,
		`{"$defs":{"a":{"$ref":"#/$defs/a"}},"$ref":"#/$defs/a"}`, `{"enum":[1,1.0]}`, "[",
	} {
		f.Add([]byte(seed))
	}
	instances := [][]byte{[]byte("null"), []byte("0"), []byte(`""`), []byte("{}"), []byte("[1,1]"), []byte(`{"at":"2026-11-05T00:00:00Z"}`)}
	f.Fuzz(func(t *testing.T, raw []byte) {
		schema, err := AdmitSchema(raw)
		again, againErr := AdmitSchema(raw)
		if (err == nil) != (againErr == nil) {
			t.Fatalf("admission of %q is not deterministic: %v then %v", raw, err, againErr)
		}
		if err != nil {
			return
		}
		for _, instance := range instances {
			if (schema.Validate(instance) == nil) != (again.Validate(instance) == nil) {
				t.Fatalf("validation of %s against %q is not deterministic", instance, raw)
			}
		}
	})
}

func TestParseDigestAdmitsOnlyCanonicalSHA256(t *testing.T) {
	valid := strings.Repeat("0123456789abcdef", 4)
	digest, err := ParseDigest(valid)
	if err != nil || digest.String() != valid || digest.Validate() != nil {
		t.Fatalf("ParseDigest(valid) = %q, %v", digest, err)
	}
	for _, text := range []string{"", strings.ToUpper(valid), valid[:63], valid + "0", strings.Repeat("g", 64)} {
		if _, err := ParseDigest(text); !errors.Is(err, ErrInvalidDigest) {
			t.Errorf("ParseDigest(%q) error = %v", text, err)
		}
	}
	if !errors.Is(Digest{}.Validate(), ErrInvalidDigest) {
		t.Fatal("zero digest validated")
	}
}

func TestDigesterMatchesTheSHA256OfItsCompleteInput(t *testing.T) {
	digester := NewDigester()
	for _, chunk := range []string{"release ", "", "manifest"} {
		_, err := digester.Write([]byte(chunk))
		testcheck.NoError(t, err)
	}
	want, err := ParseDigest("e9f7359e3fad0ccdab66e940bc938312b0393330c5467fb52c6c3859c6f01879")
	testcheck.NoError(t, err)
	if got := digester.Digest(); got != want || Hash([]byte("release manifest")) != want {
		t.Fatalf("streamed digest = %s, want %s", got, want)
	}
}

func TestDigestTextEncodingRoundTripsWithoutRepair(t *testing.T) {
	digest := Hash([]byte("release"))
	text, err := digest.MarshalText()
	testcheck.NoError(t, err)
	var decoded Digest
	if err := decoded.UnmarshalText(text); err != nil || decoded != digest {
		t.Fatalf("round trip = %q, %v", decoded, err)
	}
	testcheck.Error(t, decoded.UnmarshalText([]byte(strings.ToUpper(digest.String()))), "noncanonical digest text decoded")
}

func TestDigestSQLEncodingRoundTripsThroughParsing(t *testing.T) {
	digest := Hash([]byte("release"))
	stored, err := digest.Value()
	testcheck.NoError(t, err)
	var scanned Digest
	if err := scanned.Scan(stored); err != nil || scanned != digest {
		t.Fatalf("scan = %q, %v", scanned, err)
	}
	if err := scanned.Scan([]byte("not a digest")); !errors.Is(err, ErrInvalidDigest) {
		t.Fatalf("scan(noncanonical) error = %v", err)
	}
}
