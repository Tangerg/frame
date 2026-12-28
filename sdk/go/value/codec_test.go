package value_test

import (
	jsonv1 "encoding/json"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
	"github.com/Tangerg/scope/jsonschema"
	validation "github.com/santhosh-tekuri/jsonschema/v6"
)

type decoderOnly string

func (*decoderOnly) UnmarshalJSON([]byte) error { return nil }
func (decoderOnly) JSONSchemaModel() any        { return "" }

type encoderOnly string

func (v encoderOnly) MarshalJSON() ([]byte, error) { return json.Marshal(string(v)) }
func (encoderOnly) JSONSchemaModel() any           { return "" }

type unmodeledCodec string

func (v unmodeledCodec) MarshalJSON() ([]byte, error) { return json.Marshal(string(v)) }

func (v *unmodeledCodec) UnmarshalJSON(raw []byte) error {
	return json.Unmarshal(raw, (*string)(v))
}

type pointerModel string

func (v pointerModel) MarshalJSON() ([]byte, error) { return json.Marshal(string(v)) }

func (v *pointerModel) UnmarshalJSON(raw []byte) error {
	return json.Unmarshal(raw, (*string)(v))
}

func (*pointerModel) JSONSchemaModel() any { return "" }

func TestCustomCodecsRequireBothDirectionsAndAnOwnedModel(t *testing.T) {
	for _, sample := range []struct {
		typeOf reflect.Type
		schema func() ([]byte, error)
	}{
		{reflect.TypeFor[decoderOnly](), framevalue.SchemaFor[decoderOnly]},
		{reflect.TypeFor[encoderOnly](), framevalue.SchemaFor[encoderOnly]},
		{reflect.TypeFor[unmodeledCodec](), framevalue.SchemaFor[unmodeledCodec]},
		{reflect.TypeFor[pointerModel](), framevalue.SchemaFor[pointerModel]},
	} {
		t.Run(sample.typeOf.String(), func(t *testing.T) {
			testcheck.Error(t, framevalue.ValidateType(sample.typeOf), "incomplete custom codec admitted")
			_, err := sample.schema()
			testcheck.Error(t, err, "incomplete custom codec published a schema")
		})
	}
}

func TestModeledNumberPreservesValuesBeyondMachineFloats(t *testing.T) {
	schemaJSON, err := framevalue.SchemaFor[framevalue.Number]()
	testcheck.NoError(t, err)
	schema, err := framevalue.AdmitSchema(schemaJSON)
	testcheck.NoError(t, err)
	const raw = "1.000000000000000000001e400"
	testcheck.NoError(t, schema.Validate([]byte(raw)))
	var number framevalue.Number
	if err := framevalue.DecodeValue(jsontext.Value(raw), &number, "number"); err != nil || number.String() != raw {
		t.Fatalf("owned numeric codec lost its model: %s, %v", number.String(), err)
	}
}

type boundaryPhase string

func (boundaryPhase) JSONSchemaEnum() []string { return []string{"draft", "ready"} }

type boundaryRecord struct {
	ID    string        `json:"id"`
	Phase boundaryPhase `json:"phase"`
	Items []string      `json:"items"`
	Pair  [2]bool       `json:"pair"`
	Count int8          `json:"count"`
}

type boundaryCodec struct{ original string }

var errBoundaryCodec = errors.New("test: admitted value reached its codec")

const boundaryRecordJSON = `{"id":"original","phase":"ready","items":[],"pair":[true,false],"count":127}`

func (boundaryCodec) JSONSchemaModel() any { return boundaryRecord{} }

func (boundaryCodec) MarshalJSON() ([]byte, error) {
	return []byte(boundaryRecordJSON), nil
}

func (*boundaryCodec) UnmarshalJSON([]byte) error { return errBoundaryCodec }

func TestFieldProjectionUsesTheCodecsWireModel(t *testing.T) {
	record := reflect.TypeFor[boundaryRecord]()
	for _, target := range []reflect.Type{reflect.TypeFor[boundaryCodec](), reflect.TypeFor[*boundaryCodec](), reflect.PointerTo(record)} {
		if got, want := framevalue.Fields(target), framevalue.Fields(record); !slices.Equal(got, want) {
			t.Errorf("fields of %s = %v, want %v", target, got, want)
		}
	}
	if fields := framevalue.Fields(reflect.TypeFor[framevalue.Digest]()); len(fields) != 0 {
		t.Errorf("string-encoded digest has object members: %v", fields)
	}
}

func TestDecodeValueUsesThePublishedEnumVocabulary(t *testing.T) {
	descriptor, err := framevalue.SchemaFor[boundaryPhase]()
	testcheck.NoError(t, err)
	schema, err := framevalue.AdmitSchema(descriptor)
	testcheck.NoError(t, err)
	for _, raw := range []string{`"invented"`, `""`, `null`, `42`} {
		if err := schema.Validate([]byte(raw)); err == nil {
			t.Fatalf("published vocabulary admitted %s", raw)
		}
		phase := boundaryPhase("ready")
		if err := framevalue.DecodeValue(jsontext.Value(raw), &phase, "phase"); err == nil || phase != "ready" {
			t.Errorf("typed decoding contradicted the original enum for %s: %q, %v", raw, phase, err)
		}
	}
	for _, raw := range []string{`"draft"`, `"ready"`} {
		var phase boundaryPhase
		testcheck.NoError(t, framevalue.DecodeValue(jsontext.Value(raw), &phase, "phase"))
	}
}

func TestDecodeValueAdmitsTheCompleteModelBeforeCallingCodecs(t *testing.T) {
	for _, raw := range []string{
		`null`, `{}`, `[]`,
		`{"id":"changed","phase":"ready","items":[],"pair":[true,false]}`,
		`{"id":"changed","phase":"ready","items":[],"pair":[true,false],"count":128}`,
		`{"id":"changed","phase":"ready","items":[],"pair":[true],"count":127}`,
		`{"id":"changed","phase":"ready","items":null,"pair":[true,false],"count":127}`,
		`{"id":"changed","phase":"invented","items":[],"pair":[true,false],"count":127}`,
		`{"id":42,"phase":"ready","items":[],"pair":[true,false],"count":127}`,
		`{"id":"changed","phase":"ready","items":[],"pair":[true,false],"count":127,"extra":true}`,
	} {
		t.Run(raw, func(t *testing.T) {
			original := boundaryCodec{original: "preserved"}
			err := framevalue.DecodeValue(jsontext.Value(raw), &original, "record")
			if err == nil || errors.Is(err, errBoundaryCodec) || original.original != "preserved" {
				t.Fatalf("invalid wire model reached its codec or changed its owner: %#v, %v", original, err)
			}
		})
	}
	original := boundaryCodec{original: "preserved"}
	if err := framevalue.DecodeValue(jsontext.Value(boundaryRecordJSON), &original, "record"); !errors.Is(err, errBoundaryCodec) || original.original != "preserved" {
		t.Fatalf("admitted codec failure lost its cause or changed the destination: %#v, %v", original, err)
	}
}

func TestDecodeValueChecksSiblingFieldsBeforeCallingACodec(t *testing.T) {
	type request struct {
		First boundaryCodec `json:"first"`
		Last  string        `json:"last"`
	}
	for _, raw := range []string{
		`{"first":` + boundaryRecordJSON + `}`,
		`{"first":` + boundaryRecordJSON + `,"last":42}`,
		`{"first":` + boundaryRecordJSON + `,"last":"kept","extra":true}`,
	} {
		var decoded request
		if err := framevalue.DecodeValue(jsontext.Value(raw), &decoded, "request"); err == nil || errors.Is(err, errBoundaryCodec) {
			t.Errorf("incomplete sibling shape reached its first codec: %s, %v", raw, err)
		}
	}
}

func TestFloatRangeRefusalPrecedesSiblingCodec(t *testing.T) {
	type score float32
	type request struct {
		First  boundaryCodec `json:"first"`
		Scores []score       `json:"scores"`
		Weight float64       `json:"weight"`
	}
	for tail, pointer := range map[string]jsontext.Pointer{
		`"scores":[1.5,1e39],"weight":0`:          "/scores/1",
		`"scores":[3.4028235e38],"weight":-1e309`: "/weight",
	} {
		var dst request
		raw := jsontext.Value(`{"first":` + boundaryRecordJSON + `,` + tail + `}`)
		shape, ok := errors.AsType[*framevalue.ShapeError](framevalue.DecodeValue(raw, &dst, "request"))
		if !ok || shape.JSONPointer != pointer {
			t.Fatalf("DecodeValue(%s) = %v, want a refusal at %s", raw, shape, pointer)
		}
	}
}

type narrowedPhase struct{ value string }

func (narrowedPhase) JSONSchemaModel() any              { return boundaryPhase("") }
func (narrowedPhase) JSONSchemaEnum() []string          { return []string{"ready", "closed"} }
func (v narrowedPhase) MarshalJSON() ([]byte, error)    { return json.Marshal(v.value) }
func (v *narrowedPhase) UnmarshalJSON(raw []byte) error { return json.Unmarshal(raw, &v.value) }

type wrappedPhase struct{ inner narrowedPhase }

func (wrappedPhase) JSONSchemaModel() any              { return narrowedPhase{} }
func (v wrappedPhase) MarshalJSON() ([]byte, error)    { return json.Marshal(v.inner.value) }
func (v *wrappedPhase) UnmarshalJSON(raw []byte) error { return json.Unmarshal(raw, &v.inner.value) }

type observedDigest struct{ framevalue.Digest }

var digestModelReads int

func (d observedDigest) JSONSchemaModel() any {
	digestModelReads++
	return d.Digest.JSONSchemaModel()
}

func TestDecodeReadsTypeDeclarationsOnceIndependentlyOfValueCount(t *testing.T) {
	digest := framevalue.Hash([]byte("release"))
	digestModelReads = 0
	for _, n := range []int{1, 32, 32} {
		raw, err := json.Marshal(slices.Repeat([]framevalue.Digest{digest}, n))
		testcheck.NoError(t, err)
		var decoded []observedDigest
		testcheck.NoError(t, framevalue.DecodeValue(raw, &decoded, "releases"))
		if len(decoded) != n || slices.ContainsFunc(decoded, func(d observedDigest) bool { return d.Digest != digest }) {
			t.Fatalf("decoded release digests: %v", decoded)
		}
	}
	if digestModelReads > 1 {
		t.Errorf("read the same type declaration %d times across decodes", digestModelReads)
	}
}

func checkComposedEnum[T any](t *testing.T) {
	t.Helper()
	descriptor, err := framevalue.SchemaFor[T]()
	testcheck.NoError(t, err)
	schema, err := framevalue.AdmitSchema(descriptor)
	testcheck.NoError(t, err)
	for _, raw := range []string{`"ready"`, `"draft"`, `"closed"`, `"invented"`} {
		var decoded T
		admitted := raw == `"ready"`
		if got := schema.Validate([]byte(raw)) == nil; got != admitted {
			t.Errorf("published model intersection for %s = %v", raw, got)
		}
		if got := framevalue.DecodeValue(jsontext.Value(raw), &decoded, "phase") == nil; got != admitted {
			t.Errorf("decoded model intersection for %s = %v", raw, got)
		}
	}
}

func TestCodecCompositionPreservesEveryOwnedVocabulary(t *testing.T) {
	t.Run("narrowed model", checkComposedEnum[narrowedPhase])
	t.Run("composed model", checkComposedEnum[wrappedPhase])
}

type reorderedPhase struct{ narrowedPhase }
type disjointPhase struct{ narrowedPhase }
type repeatedPhase struct{ narrowedPhase }

func (reorderedPhase) JSONSchemaEnum() []string { return []string{"closed", "ready", "draft"} }
func (disjointPhase) JSONSchemaEnum() []string  { return []string{"closed"} }
func (repeatedPhase) JSONSchemaEnum() []string  { return []string{"closed", "ready", "closed"} }

func TestCodecVocabularyKeepsOuterOrderAndEmptyIntersection(t *testing.T) {
	ordered, err := framevalue.EncodingOf(reflect.TypeFor[reorderedPhase]())
	testcheck.NoError(t, err)
	if !slices.Equal(ordered.Enum, []string{"ready", "draft"}) {
		t.Fatalf("codec order lost in model intersection: %v", ordered.Enum)
	}
	empty, err := framevalue.EncodingOf(reflect.TypeFor[disjointPhase]())
	testcheck.NoError(t, err)
	if empty.Enum == nil || len(empty.Enum) != 0 {
		t.Fatalf("disjoint vocabularies became %#v", empty.Enum)
	}
	for _, raw := range []string{`"closed"`, `"ready"`} {
		testcheck.Error(t, framevalue.DecodeValue(jsontext.Value(raw), new(disjointPhase), "phase"), "empty vocabulary accepted a member")
	}
	testcheck.Error(t, framevalue.ValidateType(reflect.TypeFor[repeatedPhase]()), "intersection hid duplicate codec members")
}

type numericPhase int

func (numericPhase) JSONSchemaEnum() []string { return []string{"ready"} }

type pointerPhase string

func (*pointerPhase) JSONSchemaEnum() []string { return []string{"ready"} }

type emptyPhase string

func (emptyPhase) JSONSchemaEnum() []string { return nil }

type duplicatePhase string

func (duplicatePhase) JSONSchemaEnum() []string { return []string{"ready", "ready"} }

type invalidUTF8Phase string

func (invalidUTF8Phase) JSONSchemaEnum() []string { return []string{string([]byte{0xff})} }

func TestEnumConstructionRejectsInvalidDeclarations(t *testing.T) {
	for _, source := range []reflect.Type{reflect.TypeFor[numericPhase](), reflect.TypeFor[pointerPhase](), reflect.TypeFor[emptyPhase](), reflect.TypeFor[duplicatePhase](), reflect.TypeFor[invalidUTF8Phase]()} {
		if err := framevalue.ValidateType(source); err == nil {
			t.Errorf("invalid enum declaration %s was admitted", source)
		}
	}
	t.Run("empty published enum", rejectLossyType[emptyPhase])
}

func FuzzDecodeValueAgreesWithItsDeclaredModel(f *testing.F) {
	descriptor, err := framevalue.SchemaFor[boundaryCodec]()
	if err != nil {
		f.Fatal(err)
	}
	schema, err := framevalue.AdmitSchema(descriptor)
	if err != nil {
		f.Fatal(err)
	}
	for _, seed := range []string{boundaryRecordJSON, `{}`, `null`, `{"phase":"invented"}`, `{"id":"kept","phase":"draft","items":["item"],"pair":[false,true],"count":-128}`} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, raw []byte) {
		schemaErr := schema.Validate(raw)
		if errors.Is(schemaErr, framevalue.ErrLimit) {
			return
		}
		var decoded boundaryCodec
		decodeErr := framevalue.DecodeValue(jsontext.Value(raw), &decoded, "record")
		if errors.Is(decodeErr, errBoundaryCodec) != (schemaErr == nil) {
			t.Fatalf("wire model and codec admission disagree for %s: schema=%v, decode=%v", raw, schemaErr, decodeErr)
		}
	})
}

type privateEmbeddedValue struct {
	Value string `json:"value"`
}

type PublicEmbeddedValue struct {
	Value string `json:"value"`
}

type privatePointerEmbedding struct{ *privateEmbeddedValue }
type privateValueEmbedding struct{ privateEmbeddedValue }
type publicPointerEmbedding struct{ *PublicEmbeddedValue }

func TestUnallocatableEmbeddedPointerIsRejectedBeforePublishingItsSchema(t *testing.T) {
	testcheck.Error(t, framevalue.ValidateType(reflect.TypeFor[privatePointerEmbedding]()), "unexported embedded pointer was admitted")
	_, err := framevalue.SchemaFor[privatePointerEmbedding]()
	testcheck.Error(t, err, "published a schema that the fresh typed decoder cannot consume")
	original := privatePointerEmbedding{privateEmbeddedValue: &privateEmbeddedValue{Value: "original"}}
	testcheck.Error(t, framevalue.DecodeValue(jsontext.Value(`{"value":"replacement"}`), &original, "input"), "preinitialized destination bypassed type admission")
	testcheck.Equal(t, original.Value, "original", "refused input changed its destination")
}

func TestAllocatableEmbeddedFieldsShareSchemaAndCodec(t *testing.T) {
	for _, test := range []struct {
		name   string
		target reflect.Type
		schema func() ([]byte, error)
	}{
		{"private value", reflect.TypeFor[privateValueEmbedding](), framevalue.SchemaFor[privateValueEmbedding]},
		{"public pointer", reflect.TypeFor[publicPointerEmbedding](), framevalue.SchemaFor[publicPointerEmbedding]},
	} {
		t.Run(test.name, func(t *testing.T) {
			testcheck.NoError(t, framevalue.ValidateType(test.target))
			descriptor, err := test.schema()
			testcheck.NoError(t, err)
			schema, err := framevalue.AdmitSchema(descriptor)
			testcheck.NoError(t, err)
			raw := jsontext.Value(`{"value":"preserved"}`)
			testcheck.NoError(t, schema.Validate(raw))
			destination := reflect.New(test.target).Interface()
			testcheck.ErrorIs(t, framevalue.DecodeValue(raw, destination, "input"), nil, "schema admitted a value the decoder refused")
			encoded, err := framevalue.EncodeJSON(destination)
			if err != nil || encoded.String() != string(raw) {
				t.Fatalf("embedded value did not round trip: %s, %v", encoded.String(), err)
			}
		})
	}
}

type restrictedMapKey string

func (k restrictedMapKey) MarshalText() ([]byte, error) { return []byte(k), nil }

func (k *restrictedMapKey) UnmarshalText(raw []byte) error {
	if string(raw) != "allowed" {
		return errors.New("key is outside the domain")
	}
	*k = restrictedMapKey(raw)
	return nil
}

func (restrictedMapKey) JSONSchemaModel() any { return mapKeyModel("") }

type mapKeyModel string

func (mapKeyModel) JSONSchemaEnum() []string { return []string{"allowed"} }

func TestMapKeysCannotAcquireAnUnprojectedCodec(t *testing.T) {
	for _, sample := range []struct {
		typeOf reflect.Type
		schema func() ([]byte, error)
	}{
		{reflect.TypeFor[map[restrictedMapKey]string](), framevalue.SchemaFor[map[restrictedMapKey]string]},
		{reflect.TypeFor[map[encoderOnly]string](), framevalue.SchemaFor[map[encoderOnly]string]},
		{reflect.TypeFor[map[decoderOnly]string](), framevalue.SchemaFor[map[decoderOnly]string]},
	} {
		t.Run(sample.typeOf.String(), func(t *testing.T) {
			testcheck.Error(t, framevalue.ValidateType(sample.typeOf), "map keys acquired an unprojected codec")
			_, err := sample.schema()
			testcheck.Error(t, err, "map schema omitted its key codec's constraints")
		})
	}
}

func TestMapKeysCannotAcquireAnUnprojectedEnum(t *testing.T) {
	rejectLossyType[map[mapKeyModel]string](t)
}

type plainMapKey string

func TestStringMapKeysRetainTheirNames(t *testing.T) {
	checkMapKeyNames[string](t)
	checkMapKeyNames[plainMapKey](t)
}

func checkMapKeyNames[K ~string](t *testing.T) {
	t.Helper()
	rawSchema, err := framevalue.SchemaFor[map[K]string]()
	testcheck.NoError(t, err)
	schema, err := framevalue.AdmitSchema(rawSchema)
	testcheck.NoError(t, err)
	const raw = `{"arbitrary/name":"value","世界":"字"}`
	testcheck.NoError(t, schema.Validate([]byte(raw)))
	var decoded map[K]string
	testcheck.NoError(t, framevalue.DecodeValue([]byte(raw), &decoded, "map"))
	if !reflect.DeepEqual(decoded, map[K]string{"arbitrary/name": "value", "世界": "字"}) {
		t.Fatalf("map names changed: %v", decoded)
	}
}

func TestNumberCodecPreservesExactLexemesAcrossBothJSONAPIs(t *testing.T) {
	for _, literal := range []string{"0", "-0", "2.50", "1e0", "9007199254740993", "18446744073709551616", "1e400"} {
		t.Run(literal, func(t *testing.T) {
			number, err := framevalue.ParseNumber([]byte(literal))
			testcheck.NoError(t, err)
			testcheck.Equal(t, number.String(), literal, "number changed")
			for _, codec := range []struct {
				marshal   func(any) ([]byte, error)
				unmarshal func([]byte, any) error
			}{
				{jsonv1.Marshal, jsonv1.Unmarshal},
				{func(v any) ([]byte, error) { return json.Marshal(v) }, func(b []byte, v any) error { return json.Unmarshal(b, v) }},
			} {
				var decoded struct {
					Value framevalue.Number `json:"value"`
				}
				wire := []byte(`{"value":` + literal + `}`)
				testcheck.NoError(t, codec.unmarshal(wire, &decoded))
				encoded, err := codec.marshal(decoded)
				if err != nil || string(encoded) != string(wire) {
					t.Fatalf("roundtrip %s: %s, %v", wire, encoded, err)
				}
			}
		})
	}
}

func TestOwnedNumbersKeepTheirSpellingInsideANormalizingEncoder(t *testing.T) {
	document, err := framevalue.ParseJSON([]byte(`[-0,1e0,9007199254740993]`))
	testcheck.NoError(t, err)
	number, err := framevalue.ParseNumber([]byte("1.00e400"))
	testcheck.NoError(t, err)
	wire, err := json.Marshal([]any{document, number, jsontext.Value("2.50")},
		jsontext.CanonicalizeRawInts(true), jsontext.CanonicalizeRawFloats(true))
	testcheck.NoError(t, err)
	testcheck.Equal(t, string(wire), `[[-0,1e0,9007199254740993],1.00e400,2.5]`, "numeric policy escaped its owner")
}

func TestNumberRefusesNonNumbersWithoutReplacingTheOriginalValue(t *testing.T) {
	number, err := framevalue.ParseNumber([]byte("2.50"))
	testcheck.NoError(t, err)
	for _, wire := range []string{"", `null`, `"1"`, `true`, `{}`, `[]`, `01`, `NaN`} {
		if err := number.UnmarshalJSON([]byte(wire)); err == nil {
			t.Fatalf("accepted %q", wire)
		}
		testcheck.Equal(t, number.String(), "2.50", "failed decode replaced original value")
	}
	_, err = json.Marshal(framevalue.Number{})
	testcheck.Error(t, err, "absent number encoded as a value")
}

func BenchmarkDecodeNumericDocument(b *testing.B) {
	type document struct {
		Sequence []uint64 `json:"sequence"`
		Token    any      `json:"token"`
	}
	raw := []byte(`{"sequence":[` + strings.Repeat("18446744073709551615,", 31) + `1e3],"token":9007199254740993}`)
	b.ReportAllocs()
	for b.Loop() {
		var decoded document
		testcheck.NoError(b, framevalue.DecodeValue(raw, &decoded, "document"))
	}
}

func TestNumbersKeepEveryLiteralItDecoded(t *testing.T) {
	t.Parallel()
	const document = `{"id":9007199254740993,"bound":1e400,"nested":{"list":[1,2.50,-0]},` +
		`"text":"x","flag":true,"absent":null}`

	var decoded any
	testcheck.ErrorIs(t, json.Unmarshal([]byte(document), &decoded, framevalue.Numbers()), nil, "unmarshal")
	object, isObject := decoded.(map[string]any)
	if !isObject {
		t.Fatalf("decoded %T, want map[string]any", decoded)
	}
	for member, want := range map[string]string{"id": "9007199254740993", "bound": "1e400"} {
		number, isNumber := object[member].(jsonv1.Number)
		if !isNumber {
			t.Fatalf("member %q decoded %T, want json.Number", member, object[member])
		}
		if number.String() != want {
			t.Errorf("member %q = %s, want %s", member, number, want)
		}
	}
	list, isList := object["nested"].(map[string]any)["list"].([]any)
	if !isList || len(list) != 3 {
		t.Fatalf("nested list = %#v", object["nested"])
	}
	if number, isNumber := list[2].(jsonv1.Number); !isNumber || number.String() != "-0" {
		t.Errorf("nested element = %#v, want json.Number(-0)", list[2])
	}

	if object["text"] != "x" || object["flag"] != true || object["absent"] != nil {
		t.Errorf("non-numeric members changed: %#v", object)
	}

	encoded, err := json.Marshal(decoded, json.Deterministic(true))
	testcheck.ErrorIs(t, err, nil, "marshal")
	const want = `{"absent":null,"bound":1e400,"flag":true,"id":9007199254740993,` +
		`"nested":{"list":[1,2.50,-0]},"text":"x"}`
	if string(encoded) != want {
		t.Errorf("re-encoded\n got %s\nwant %s", encoded, want)
	}
}

func TestNumbersDoesNotExposeTheInternalDecoderSet(t *testing.T) {
	decoders, ok := json.GetOption(framevalue.Numbers(), json.WithUnmarshalers)
	if !ok {
		t.Fatal("missing number decoders")
	}
	*decoders = json.Unmarshalers{}
	var n uint64
	testcheck.NoError(t, framevalue.DecodeValue([]byte("1e3"), &n, "count"))
	testcheck.Equal(t, n, uint64(1000), "external options replaced the internal decoder")
}

func TestNumbersLeaveTypedDestinationsAlone(t *testing.T) {
	t.Parallel()
	var typed struct {
		Count int     `json:"count"`
		Ratio float64 `json:"ratio"`
	}
	testcheck.ErrorIs(t, json.Unmarshal([]byte(`{"count":7,"ratio":0.5}`), &typed, framevalue.Numbers()), nil, "unmarshal")
	if typed.Count != 7 || typed.Ratio != 0.5 {
		t.Errorf("typed destination = %+v", typed)
	}
}

func TestDefinedOpaqueFieldsKeepExactNumbers(t *testing.T) {
	type payload any
	type record struct {
		ID     payload    `json:"id"`
		Bounds []*payload `json:"bounds"`
	}
	raw := []byte(`{"id":9007199254740993,"bounds":[1e400,-0]}`)
	for _, decode := range []func(*record) error{
		func(dst *record) error { return framevalue.DecodeValue(raw, dst, "record") },
		func(dst *record) error { return json.Unmarshal(raw, dst, framevalue.Numbers()) },
	} {
		var got record
		testcheck.NoError(t, decode(&got))
		if got.ID != jsonv1.Number("9007199254740993") || len(got.Bounds) != 2 ||
			*got.Bounds[0] != jsonv1.Number("1e400") || *got.Bounds[1] != jsonv1.Number("-0") {
			t.Fatalf("lost opaque number: %#v", got)
		}
	}
}

type signedAlias int64
type unsignedAlias uint64

func TestIntegerDecodingUsesExactNumericValue(t *testing.T) {
	for _, sample := range []struct {
		raw  string
		want any
	}{
		{"1.0", int(1)},
		{"1e0", int8(1)},
		{"-1.2500e2", int16(-125)},
		{"127.000", int8(127)},
		{"-1.28e2", int8(-128)},
		{"2550e-1", uint8(255)},
		{"327670e-1", int16(32767)},
		{"65535.0", uint16(65535)},
		{"2147483647e0", int32(2147483647)},
		{"4294967295.000", uint32(4294967295)},
		{"9.007199254740993e15", signedAlias(9007199254740993)},
		{"-9.223372036854775808e18", int64(-9223372036854775808)},
		{"9.223372036854775807e18", int64(9223372036854775807)},
		{"1.8446744073709551615e19", unsignedAlias(18446744073709551615)},
		{"-0", uint(0)},
		{"-0.000e999999999999999999999", uint(0)},
		{"0e-999999999999999999999", int(0)},
	} {
		t.Run(fmt.Sprintf("%s/%T", sample.raw, sample.want), func(t *testing.T) {
			target := reflect.New(reflect.TypeOf(sample.want))
			testcheck.NoError(t, framevalue.DecodeValue(jsontext.Value(sample.raw), target.Interface(), "value"))
			if !reflect.DeepEqual(target.Elem().Interface(), sample.want) {
				t.Fatalf("got %v, want %v", target.Elem().Interface(), sample.want)
			}
		})
	}
}

func TestIntegerDecodingRefusesFractionsAndOverflowWithoutPublishing(t *testing.T) {
	for _, sample := range []struct {
		raw string
		dst any
	}{
		{"1.1", new(int)},
		{"1e-1", new(int)},
		{"128e0", new(int8)},
		{"-129.0", new(int8)},
		{"256.0", new(uint8)},
		{"-1e0", new(uint64)},
		{"9223372036854775808.0", new(int64)},
		{"18446744073709551616e0", new(uint64)},
		{"100e9223372036854775807", new(int64)},
		{"1e-9223372036854775808", new(int64)},
		{"1e999999999999999999999", new(int)},
	} {
		t.Run(fmt.Sprintf("%s/%T", sample.raw, sample.dst), func(t *testing.T) {
			before := reflect.ValueOf(sample.dst).Elem().Interface()
			testcheck.Error(t, framevalue.DecodeValue(jsontext.Value(sample.raw), sample.dst, "value"), "unrepresentable integer admitted")
			if !reflect.DeepEqual(reflect.ValueOf(sample.dst).Elem().Interface(), before) {
				t.Fatal("refused integer changed its destination")
			}
		})
	}
}

type customInteger int

func (n *customInteger) UnmarshalJSON(raw []byte) error {
	if string(raw) != "1.0" {
		return fmt.Errorf("unexpected custom input %s", raw)
	}
	*n = 42
	return nil
}

func TestIntegerDecodingPreservesCustomDecoderAuthority(t *testing.T) {
	var result struct {
		Custom customInteger  `json:"custom"`
		List   []signedAlias  `json:"list"`
		Map    map[string]int `json:"map"`
	}
	testcheck.NoError(t, json.Unmarshal([]byte(`{"custom":1.0,"list":[2e0],"map":{"n":3.0}}`), &result, framevalue.Numbers()))
	if result.Custom != 42 || result.List[0] != 2 || result.Map["n"] != 3 {
		t.Fatalf("nested or custom decoding changed: %+v", result)
	}
}

type wrappedJSON struct{ framevalue.JSON }
type wrappedNumber struct{ framevalue.Number }

type modeledJSON struct{ document framevalue.JSON }

func (v modeledJSON) MarshalJSON() ([]byte, error) { return v.document.MarshalJSON() }

func (v *modeledJSON) UnmarshalJSON(raw []byte) error {
	return v.document.UnmarshalJSON(raw)
}

func (modeledJSON) JSONSchemaModel() any { return jsonv1.RawMessage{} }

type streamingJSON struct{ document framevalue.JSON }

func (v streamingJSON) MarshalJSONTo(encoder *jsontext.Encoder) error {
	return encoder.WriteValue(v.document.Bytes())
}

func (v *streamingJSON) UnmarshalJSONFrom(decoder *jsontext.Decoder) error {
	raw, err := decoder.ReadValue()
	if err != nil {
		return err
	}
	return v.document.UnmarshalJSON(raw)
}

func (streamingJSON) JSONSchemaModel() any { return jsonv1.RawMessage{} }

func modelRoundTrip[T any](t *testing.T, raw, expected string) {
	t.Helper()
	descriptor, err := framevalue.SchemaFor[T]()
	testcheck.NoError(t, err)
	schema, err := framevalue.AdmitSchema(descriptor)
	testcheck.NoError(t, err)
	if err := schema.Validate([]byte(raw)); err != nil {
		t.Fatalf("schema refused %s: %v", raw, err)
	}
	var decoded T
	if err := framevalue.DecodeValue(jsontext.Value(raw), &decoded, "input"); err != nil {
		t.Fatalf("codec model admitted %s but typed decoding refused it: %v", raw, err)
	}
	encoded, err := framevalue.EncodeJSON(decoded)
	if err != nil || encoded.String() != expected {
		t.Fatalf("decoded value changed %s into %s, want %s: %v", raw, encoded, expected, err)
	}
}

func TestNullableModelsOwnRootAndNestedNull(t *testing.T) {
	t.Run("promoted codec", func(t *testing.T) { modelRoundTrip[wrappedJSON](t, `null`, `null`) })
	t.Run("explicit codec", func(t *testing.T) { modelRoundTrip[modeledJSON](t, `null`, `null`) })
	t.Run("streaming codec", func(t *testing.T) { modelRoundTrip[streamingJSON](t, `null`, `null`) })
	t.Run("required field", func(t *testing.T) {
		modelRoundTrip[struct {
			Payload wrappedJSON `json:"payload"`
		}](t, `{"payload":null}`, `{"payload":null}`)
	})
	t.Run("modeled field", func(t *testing.T) {
		modelRoundTrip[struct {
			Payload modeledJSON `json:"payload"`
		}](t, `{"payload":null}`, `{"payload":null}`)
	})
	t.Run("omitzero field", func(t *testing.T) {
		modelRoundTrip[struct {
			Payload wrappedJSON `json:"payload,omitzero"`
		}](t, `{"payload":null}`, `{"payload":null}`)
	})
	t.Run("absent omitzero field", func(t *testing.T) {
		modelRoundTrip[struct {
			Payload wrappedJSON `json:"payload,omitzero"`
		}](t, `{}`, `{}`)
	})
	t.Run("slice element", func(t *testing.T) { modelRoundTrip[[]wrappedJSON](t, `[null]`, `[null]`) })
	t.Run("map value", func(t *testing.T) { modelRoundTrip[map[string]modeledJSON](t, `{"key":null}`, `{"key":null}`) })
	t.Run("opaque root", func(t *testing.T) { modelRoundTrip[framevalue.JSON](t, `null`, `null`) })
	t.Run("opaque field", func(t *testing.T) {
		modelRoundTrip[struct {
			Payload framevalue.JSON `json:"payload"`
		}](t, `{"payload":null}`, `{"payload":null}`)
	})
	t.Run("raw message", func(t *testing.T) { modelRoundTrip[jsonv1.RawMessage](t, `null`, `null`) })
	t.Run("raw text", func(t *testing.T) { modelRoundTrip[jsontext.Value](t, `null`, `null`) })
	t.Run("interface", func(t *testing.T) { modelRoundTrip[any](t, `null`, `null`) })
	t.Run("pointer root", func(t *testing.T) { modelRoundTrip[*wrappedJSON](t, `null`, `null`) })
	t.Run("required pointer", func(t *testing.T) {
		modelRoundTrip[struct {
			Payload *wrappedJSON `json:"payload"`
		}](t, `{"payload":null}`, `{"payload":null}`)
	})
	t.Run("pointer slice element", func(t *testing.T) { modelRoundTrip[[]*framevalue.JSON](t, `[null]`, `[null]`) })
	t.Run("pointer map value", func(t *testing.T) { modelRoundTrip[map[string]*framevalue.JSON](t, `{"key":null}`, `{"key":null}`) })
	t.Run("explicit empty omission", func(t *testing.T) {
		modelRoundTrip[struct {
			Payload wrappedJSON `json:"payload,omitempty"`
		}](t, `{"payload":null}`, `{}`)
	})
	t.Run("explicit pointer empty omission", func(t *testing.T) {
		modelRoundTrip[struct {
			Payload *wrappedJSON `json:"payload,omitempty,omitzero"`
		}](t, `{"payload":null}`, `{}`)
	})
}

func rejectLossyType[T any](t *testing.T) {
	t.Helper()
	testcheck.Error(t, framevalue.ValidateType(reflect.TypeFor[T]()), "unrepresentable declaration admitted")
	_, err := framevalue.SchemaFor[T]()
	testcheck.Error(t, err, "unrepresentable declaration published a schema")
	_, err = frame.NewMethod[struct{}, T](frame.MethodConfig{Name: "read", Kind: frame.Query})
	testcheck.Error(t, err, "unrepresentable output published a method")
	_, err = frame.NewStreamingMethod[struct{}, T, bool](frame.MethodConfig{Name: "read", Kind: frame.Query})
	testcheck.Error(t, err, "unrepresentable chunk published a stream")
	var decoded T
	testcheck.Error(t, framevalue.DecodeValue(jsontext.Value(`{}`), &decoded, "input"), "invalid declaration reached decoding")
}

func TestOmitZeroCannotCollapseOpaqueNullIntoAbsence(t *testing.T) {
	t.Run("opaque pointer", rejectLossyType[struct {
		Payload *framevalue.JSON `json:"payload,omitzero"`
	}])
	t.Run("promoted pointer", rejectLossyType[struct {
		Payload *wrappedJSON `json:"payload,omitzero"`
	}])
	t.Run("custom pointer", rejectLossyType[struct {
		Payload *streamingJSON `json:"payload,omitzero"`
	}])
	t.Run("raw pointer", rejectLossyType[struct {
		Payload *jsonv1.RawMessage `json:"payload,omitzero"`
	}])
	t.Run("interface", rejectLossyType[struct {
		Payload any `json:"payload,omitzero"`
	}])
	t.Run("pointer to interface", rejectLossyType[struct {
		Payload *any `json:"payload,omitzero"`
	}])
	t.Run("nested", rejectLossyType[[]map[string]struct {
		Payload *framevalue.JSON `json:"payload,omitzero"`
	}])
	t.Run("nonnullable pointer", func(t *testing.T) {
		type input struct {
			Name *string `json:"name,omitzero"`
		}
		modelRoundTrip[input](t, `{}`, `{}`)
		modelRoundTrip[input](t, `{"name":"kept"}`, `{"name":"kept"}`)
	})
}

type privateShape struct{ secret string }
type codecRemoved framevalue.JSON

func TestPrivateRepresentationCannotBecomeAnImplicitEmptyObject(t *testing.T) {
	t.Run("private fields", rejectLossyType[privateShape])
	t.Run("removed codec", rejectLossyType[codecRemoved])
	t.Run("nested", rejectLossyType[struct {
		Child privateShape `json:"child"`
	}])
	original := privateShape{secret: "kept"}
	if err := framevalue.DecodeValue(jsontext.Value(`{}`), &original, "input"); err == nil || original.secret != "kept" {
		t.Fatalf("invalid shape changed its destination: %#v, %v", original, err)
	}
	t.Run("empty struct", func(t *testing.T) { modelRoundTrip[struct{}](t, `{}`, `{}`) })
	t.Run("explicitly ignored field", func(t *testing.T) {
		modelRoundTrip[struct {
			Ignored string `json:"-"`
		}](t, `{}`, `{}`)
	})
}

type opaqueText string

type modelWithoutCodec string

func (modelWithoutCodec) JSONSchemaModel() any { return jsonv1.RawMessage{} }

func (v opaqueText) MarshalText() ([]byte, error) { return []byte(v), nil }

func (v *opaqueText) UnmarshalText(raw []byte) error {
	*v = opaqueText(raw)
	return nil
}

func (opaqueText) JSONSchemaModel() any { return jsonv1.RawMessage{} }

func TestTextCodecCannotClaimAnOpaqueWireModel(t *testing.T) {
	rejectLossyType[opaqueText](t)
}

func TestEncodingModelRequiresTheCodecThatOwnsIt(t *testing.T) {
	rejectLossyType[modelWithoutCodec](t)
}

func TestNullableModelAdmitsMethodOutputsAndChunks(t *testing.T) {
	method, err := frame.NewStreamingMethod[struct{}, streamingJSON, wrappedJSON](frame.MethodConfig{Name: "read", Kind: frame.Query})
	testcheck.NoError(t, err)
	null, err := framevalue.ParseJSON([]byte(framevalue.Null))
	testcheck.NoError(t, err)
	testcheck.NoError(t, method.ValidateOutput(null))
	testcheck.NoError(t, method.ValidateChunk(null))
}

func rejectTypedNull[T any](t *testing.T) {
	t.Helper()
	descriptor, err := framevalue.SchemaFor[T]()
	testcheck.NoError(t, err)
	schema, err := framevalue.AdmitSchema(descriptor)
	testcheck.NoError(t, err)
	testcheck.Error(t, schema.Validate([]byte(`null`)), "schema admitted null")
	var decoded T
	testcheck.Error(t, framevalue.DecodeValue(jsontext.Value(`null`), &decoded, "input"), "typed decoding admitted null")
}

func TestNonNullableModelsKeepTheirNullBoundary(t *testing.T) {
	t.Run("string", rejectTypedNull[string])
	t.Run("pointer", rejectTypedNull[*string])
	t.Run("number", rejectTypedNull[framevalue.Number])
	t.Run("promoted number", rejectTypedNull[wrappedNumber])
	t.Run("text codec", rejectTypedNull[framevalue.Digest])
	t.Run("slice", rejectTypedNull[[]framevalue.JSON])
	t.Run("map", rejectTypedNull[map[string]framevalue.JSON])
}

func TestTypedSchemaRejectsUnrepresentableNullAtConstruction(t *testing.T) {
	type nullable struct {
		Name *string `json:"name" jsonschema:"nullable"`
	}
	type nested struct {
		Entries []map[string]nullable `json:"entries"`
	}
	for _, derive := range []func() ([]byte, error){
		framevalue.SchemaFor[nullable], framevalue.SchemaFor[nested],
	} {
		_, err := derive()
		testcheck.Error(t, err, "schema published values its typed codec cannot consume")
	}
	_, err := frame.NewMethod[struct{}, nullable](frame.MethodConfig{Name: "read", Kind: frame.Query})
	testcheck.Error(t, err, "unsupported output type published")
	_, err = frame.NewStreamingMethod[struct{}, nullable, bool](frame.MethodConfig{Name: "read", Kind: frame.Query})
	testcheck.Error(t, err, "unsupported stream type published")
}

func TestTypedSchemaKeepsOmissionOpaqueNullAndNarrowingConstraints(t *testing.T) {
	type input struct {
		Name    *string `json:"name,omitzero"`
		Payload any     `json:"payload"`
		Count   int     `json:"count,omitzero" jsonschema:"required,minimum=1"`
	}
	rawSchema, err := framevalue.SchemaFor[input]()
	testcheck.NoError(t, err)
	schema, err := framevalue.AdmitSchema(rawSchema)
	testcheck.NoError(t, err)
	raw := jsontext.Value(`{"payload":null,"count":1.0}`)
	testcheck.NoError(t, schema.Validate(raw))
	var decoded input
	if err := framevalue.DecodeValue(raw, &decoded, "input"); err != nil || decoded.Payload != nil || decoded.Count != 1 || decoded.Name != nil {
		t.Fatalf("admitted value did not decode: %+v, %v", decoded, err)
	}
	for _, refused := range []string{`{"payload":null}`, `{"payload":null,"count":0}`, `{"name":null,"payload":null,"count":1}`} {
		if err := schema.Validate([]byte(refused)); err == nil {
			t.Fatalf("narrowed schema admitted %s", refused)
		}
	}
	opaque := reflect.StructOf([]reflect.StructField{{
		Name: "Payload", Type: reflect.TypeFor[any](), Tag: `json:"payload" jsonschema:"nullable"`,
	}})
	testcheck.Error(t, framevalue.ValidateType(opaque), "nullable tag created a second nullability declaration")
}

func TestStandardCodecsCrossWithTheirPublishedShape(t *testing.T) {
	type record struct {
		Ratio  float32           `json:"ratio"`
		Data   []byte            `json:"data"`
		At     time.Time         `json:"at"`
		Schema jsonschema.Schema `json:"schema"`
	}
	descriptor, err := framevalue.SchemaFor[record]()
	testcheck.NoError(t, err)
	schema, err := framevalue.AdmitSchema(descriptor)
	testcheck.NoError(t, err)
	sent := record{Ratio: 0.7, Data: []byte("frame"), At: time.Date(2026, 12, 10, 8, 0, 0, 1, time.UTC), Schema: jsonschema.MustParse([]byte(`{"type":"string"}`))}
	raw, err := json.Marshal(sent)
	testcheck.NoError(t, err)
	testcheck.NoError(t, schema.Validate(raw))
	var received record
	testcheck.NoError(t, framevalue.DecodeValue(raw, &received, "record"))
	if received.Ratio != sent.Ratio || string(received.Data) != "frame" || !received.At.Equal(sent.At) || string(received.Schema.JSON()) != string(sent.Schema.JSON()) {
		t.Fatalf("standard codecs changed the value: %+v", received)
	}
	const valid = `"ratio":0.7,"data":"ZnJhbWU=","at":"2026-12-10T08:00:00Z","schema":true`
	for member, refused := range map[string]string{
		"ratio":  `{"ratio":1e39,"data":"","at":"2026-12-10T08:00:00Z","schema":true}`,
		"data":   `{"ratio":0.7,"data":"ZnJhbWU","at":"2026-12-10T08:00:00Z","schema":true}`,
		"schema": `{"ratio":0.7,"data":"","at":"2026-12-10T08:00:00Z","schema":"string"}`,
	} {
		var shape *framevalue.ShapeError
		if err := framevalue.DecodeValue(jsontext.Value(refused), &received, "record"); !errors.As(err, &shape) || shape.JSONPointer != jsontext.Pointer("").AppendToken(member) {
			t.Errorf("%s was not refused by the shape pass: %v", member, err)
		}
	}
	testcheck.Error(t, framevalue.DecodeValue(jsontext.Value(`{"ratio":0.7,"data":"","at":"2026-12-31T23:59:60Z","schema":true}`), &received, "record"), "time codec admitted a leap second it cannot represent")
	testcheck.NoError(t, framevalue.DecodeValue(jsontext.Value(`{`+valid+`}`), &received, "record"))
}

func TestTypedSchemaDoesNotInterpretAnnotationTextAsShape(t *testing.T) {
	type input struct {
		Name string `json:"name" jsonschema:"description=literal\\,type=number\\,nullable"`
	}
	_, err := framevalue.SchemaFor[input]()
	testcheck.ErrorIs(t, err, nil, "annotation text changed field admission")
}

func TestTypedSchemaRejectsRedundantOpaqueNullModifiers(t *testing.T) {
	type input struct {
		Payload framevalue.JSON `json:"payload" jsonschema:"nullable"`
	}
	_, err := framevalue.SchemaFor[input]()
	testcheck.Error(t, err, "redundant nullable branch published a schema that rejects null")
}

func TestShapeAdmitsEachMemberOnce(t *testing.T) {
	shape := framevalue.Shape{Required: []string{"id", "method"}, Optional: []string{"params"}}
	for _, test := range []struct {
		name    string
		present []string
		admit   bool
	}{
		{"required", []string{"id", "method"}, true},
		{"reordered", []string{"params", "method", "id"}, true},
		{"missing", []string{"id"}, false},
		{"duplicate replaces required", []string{"id", "id"}, false},
		{"duplicate optional", []string{"id", "method", "params", "params"}, false},
		{"unknown", []string{"id", "method", "extra"}, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := shape.Admits(test.present); got != test.admit {
				t.Fatalf("Admits(%q) = %v, want %v", test.present, got, test.admit)
			}
		})
	}
}

func TestSharedSchemaProfileCorpus(t *testing.T) {
	data, err := os.ReadFile("testdata/schema-profile.json")
	testcheck.NoError(t, err)
	var cases []struct {
		Name     string              `json:"name"`
		Schema   jsonv1.RawMessage   `json:"schema"`
		Admitted bool                `json:"admitted"`
		Digest   string              `json:"digest"`
		Accepts  []jsonv1.RawMessage `json:"accepts"`
		Rejects  []jsonv1.RawMessage `json:"rejects"`
	}
	testcheck.NoError(t, jsonv1.Unmarshal(data, &cases))
	for _, test := range cases {
		t.Run(test.Name, func(t *testing.T) {
			document, err := framevalue.ParseJSON(test.Schema)
			if err != nil || document.Digest().String() != test.Digest {
				t.Fatalf("canonical schema identity changed: %v", err)
			}
			schema, err := framevalue.AdmitSchema(test.Schema)
			if (err == nil) != test.Admitted {
				t.Fatalf("admission=%v: %v", test.Admitted, err)
			}
			if err != nil {
				return
			}
			for _, sample := range test.Accepts {
				if err := schema.Validate(sample); err != nil {
					t.Errorf("rejected %s: %v", sample, err)
				}
			}
			for _, sample := range test.Rejects {
				if err := schema.Validate(sample); !framevalue.IsSchemaMismatch(err) {
					t.Errorf("Validate(%s) = %v, want a schema mismatch", sample, err)
				}
			}
		})
	}
}

func TestSchemaDiagnosticsDoNotExposeMutableRules(t *testing.T) {
	schema, err := framevalue.AdmitSchema([]byte(`{"type":"integer","minimum":10}`))
	testcheck.NoError(t, err)
	err = schema.Validate([]byte("5"))
	if !framevalue.IsSchemaMismatch(fmt.Errorf("input: %w", err)) || !strings.Contains(err.Error(), "minimum") {
		t.Fatalf("missing rejection category or diagnostic: %v", err)
	}
	if _, exposed := errors.AsType[*validation.ValidationError](err); exposed {
		t.Error("a rejected value exposed the compiled minimum")
	}

	_, err = framevalue.AdmitSchema([]byte(`{"type":7}`))
	testcheck.Error(t, err, "invalid schema admitted")
	if _, exposed := errors.AsType[*validation.SchemaValidationError](err); exposed {
		t.Error("a rejected schema exposed the shared metaschema")
	}
}

func TestDirectSchemaMatchesStillCheckOnePortableDocument(t *testing.T) {
	oversize := fmt.Appendf(nil, "[1e%d]", framevalue.PortableLimits().MaxAbsExponent+1)
	for _, declaration := range []string{"true", `{"type":"array"}`, `{"type":"object"}`, `{"type":"number"}`} {
		schema, err := framevalue.AdmitSchema([]byte(declaration))
		testcheck.NoError(t, err)
		for _, raw := range []string{`{"id":1,"id":2}`, "1 2", "[0,"} {
			if err := schema.Validate([]byte(raw)); err == nil || framevalue.IsSchemaMismatch(err) {
				t.Errorf("Validate(%s) under %s = %v, want an error for invalid JSON", raw, declaration, err)
			}
		}
		testcheck.ErrorIs(t, schema.Validate(oversize), framevalue.ErrLimit, declaration)
		match, err := schema.Matches(oversize)
		testcheck.ErrorIs(t, err, framevalue.ErrLimit, "membership needs a bounded document")
		if match {
			t.Fatal("oversized document matched")
		}
	}
}

func TestRootAndArrayNumbersShareExactBounds(t *testing.T) {
	const predicate = `{"type":"integer","minimum":-1,"exclusiveMaximum":9007199254740993}`
	for _, contract := range []struct{ schema, input string }{
		{predicate, "%s"},
		{`{"type":"array","items":` + predicate + "}", "[0,%s]"},
	} {
		schema, err := framevalue.AdmitSchema([]byte(contract.schema))
		testcheck.NoError(t, err)
		for _, number := range []string{" -1 ", "0.0", "1e2", "9007199254740992"} {
			input := fmt.Appendf(nil, contract.input, number)
			if err := schema.Validate(input); err != nil {
				t.Errorf("rejected %s: %v", input, err)
			}
		}
		for _, number := range []string{"-2", "0.5", "9007199254740993", "1e400", `"1"`} {
			input := fmt.Appendf(nil, contract.input, number)
			if err := schema.Validate(input); !framevalue.IsSchemaMismatch(err) {
				t.Errorf("Validate(%s) = %v, want a schema mismatch", input, err)
			}
		}
	}
}

func TestSchemaProfileEditsStayWithItsCaller(t *testing.T) {
	profile := framevalue.ProfileSchema()
	delete(profile.Keywords, framevalue.KeywordNot)
	profile.Keywords["custom"] = framevalue.SchemaKeyword{}
	profile.Types[0] = framevalue.SchemaTypeString

	not, known := framevalue.LookupSchemaKeyword(framevalue.KeywordNot)
	if !known || not.Children != framevalue.SchemaChildrenSchema || not.Edge != framevalue.SchemaEdgeSame {
		t.Fatal("profile edit changed not traversal")
	}
	if _, known := framevalue.LookupSchemaKeyword("custom"); known || framevalue.ProfileSchema().Types[0] != framevalue.SchemaTypeNull {
		t.Fatal("profile edit changed the portable dialect")
	}
	schema, err := framevalue.AdmitSchema([]byte(`{"not":{"type":"string"}}`))
	if err != nil || schema.Validate([]byte(`"text"`)) == nil {
		t.Fatalf("profile edit changed schema admission: %v", err)
	}
}

type textIdentifier string

func (v textIdentifier) MarshalText() ([]byte, error) { return []byte(v), nil }

func (v *textIdentifier) UnmarshalText(raw []byte) error {
	if len(raw) == 0 {
		return errors.New("identifier is required")
	}
	*v = textIdentifier(raw)
	return nil
}

func TestTextCodecCrossesAsAStringWithoutADeclaredModel(t *testing.T) {
	type named struct {
		ID textIdentifier `json:"id"`
	}
	raw, err := framevalue.SchemaFor[named]()
	testcheck.NoError(t, err)
	schema, err := framevalue.AdmitSchema(raw)
	testcheck.NoError(t, err)
	testcheck.NoError(t, schema.Validate([]byte(`{"id":"server"}`)))
	testcheck.Error(t, schema.Validate([]byte(`{"id":7}`)), "schema admitted a number for a text codec")
	var decoded named
	testcheck.NoError(t, framevalue.DecodeValue(jsontext.Value(`{"id":"server"}`), &decoded, "input"))
	if decoded.ID != "server" {
		t.Fatalf("decoded identifier = %q", decoded.ID)
	}
	testcheck.Error(t, framevalue.DecodeValue(jsontext.Value(`{"id":""}`), &decoded, "input"), "decoding bypassed the text codec's refusal")
}
