package value_test

import (
	jsonv1 "encoding/json"
	"encoding/json/jsontext"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go"
	"github.com/Tangerg/frame/sdk/go/value"
)

type wrappedJSON struct{ value.JSON }
type wrappedNumber struct{ value.Number }

type modeledJSON struct{ document value.JSON }

func (v modeledJSON) MarshalJSON() ([]byte, error) { return v.document.MarshalJSON() }
func (v *modeledJSON) UnmarshalJSON(raw []byte) error {
	return v.document.UnmarshalJSON(raw)
}
func (modeledJSON) JSONSchemaModel() any { return jsonv1.RawMessage{} }

type streamingJSON struct{ document value.JSON }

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
	descriptor, err := value.SchemaFor[T]()
	testcheck.NoError(t, err)
	schema, err := value.AdmitSchema(descriptor)
	testcheck.NoError(t, err)
	if err := schema.Validate([]byte(raw)); err != nil {
		t.Fatalf("schema refused %s: %v", raw, err)
	}
	var decoded T
	if err := value.DecodeValue(jsontext.Value(raw), &decoded, "input"); err != nil {
		t.Fatalf("codec model admitted %s but typed decoding refused it: %v", raw, err)
	}
	encoded, err := value.EncodeJSON(decoded)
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
	t.Run("opaque root", func(t *testing.T) { modelRoundTrip[value.JSON](t, `null`, `null`) })
	t.Run("raw message", func(t *testing.T) { modelRoundTrip[jsonv1.RawMessage](t, `null`, `null`) })
	t.Run("raw text", func(t *testing.T) { modelRoundTrip[jsontext.Value](t, `null`, `null`) })
	t.Run("interface", func(t *testing.T) { modelRoundTrip[any](t, `null`, `null`) })
	t.Run("pointer root", func(t *testing.T) { modelRoundTrip[*wrappedJSON](t, `null`, `null`) })
	t.Run("required pointer", func(t *testing.T) {
		modelRoundTrip[struct {
			Payload *wrappedJSON `json:"payload"`
		}](t, `{"payload":null}`, `{"payload":null}`)
	})
	t.Run("pointer slice element", func(t *testing.T) { modelRoundTrip[[]*value.JSON](t, `[null]`, `[null]`) })
	t.Run("pointer map value", func(t *testing.T) { modelRoundTrip[map[string]*value.JSON](t, `{"key":null}`, `{"key":null}`) })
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
	if err := value.ValidateType(reflect.TypeFor[T]()); err == nil {
		t.Fatal("unrepresentable declaration admitted")
	}
	if _, err := value.SchemaFor[T](); err == nil {
		t.Fatal("unrepresentable declaration published a schema")
	}
	if _, err := frame.NewMethod[struct{}, T](frame.MethodConfig{Name: "read", Kind: frame.Query}); err == nil {
		t.Fatal("unrepresentable output published a method")
	}
	if _, err := frame.NewStreamingMethod[struct{}, T, bool](frame.MethodConfig{Name: "read", Kind: frame.Query}); err == nil {
		t.Fatal("unrepresentable chunk published a stream")
	}
	var decoded T
	if err := value.DecodeValue(jsontext.Value(`{}`), &decoded, "input"); err == nil {
		t.Fatal("invalid declaration reached decoding")
	}
}

func TestOmitZeroCannotCollapseOpaqueNullIntoAbsence(t *testing.T) {
	t.Run("opaque pointer", rejectLossyType[struct {
		Payload *value.JSON `json:"payload,omitzero"`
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
		Payload *value.JSON `json:"payload,omitzero"`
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
type codecRemoved value.JSON

func TestPrivateRepresentationCannotBecomeAnImplicitEmptyObject(t *testing.T) {
	t.Run("private fields", rejectLossyType[privateShape])
	t.Run("removed codec", rejectLossyType[codecRemoved])
	t.Run("nested", rejectLossyType[struct {
		Child privateShape `json:"child"`
	}])
	original := privateShape{secret: "kept"}
	if err := value.DecodeValue(jsontext.Value(`{}`), &original, "input"); err == nil || original.secret != "kept" {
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
	testcheck.NoError(t, method.ValidateOutput(jsontext.Value(`null`)))
	testcheck.NoError(t, method.ValidateChunk(jsontext.Value(`null`)))
}

func rejectTypedNull[T any](t *testing.T) {
	t.Helper()
	descriptor, err := value.SchemaFor[T]()
	testcheck.NoError(t, err)
	schema, err := value.AdmitSchema(descriptor)
	testcheck.NoError(t, err)
	if err := schema.Validate([]byte(`null`)); err == nil {
		t.Fatal("schema admitted null")
	}
	if value.AllowsNull(reflect.TypeFor[T]()) {
		t.Fatal("encoding model admitted null")
	}
	var decoded T
	if err := value.DecodeValue(jsontext.Value(`null`), &decoded, "input"); err == nil {
		t.Fatal("typed decoding admitted null")
	}
}

func TestNonNullableModelsKeepTheirNullBoundary(t *testing.T) {
	t.Run("string", rejectTypedNull[string])
	t.Run("pointer", rejectTypedNull[*string])
	t.Run("number", rejectTypedNull[value.Number])
	t.Run("promoted number", rejectTypedNull[wrappedNumber])
	t.Run("text codec", rejectTypedNull[value.Digest])
	t.Run("slice", rejectTypedNull[[]value.JSON])
	t.Run("map", rejectTypedNull[map[string]value.JSON])
}

func TestTypedSchemaRejectsUnrepresentableNullAtConstruction(t *testing.T) {
	type nullable struct {
		Name *string `json:"name" jsonschema:"nullable"`
	}
	type nested struct {
		Entries []map[string]nullable `json:"entries"`
	}
	for _, derive := range []func() ([]byte, error){
		value.SchemaFor[nullable], value.SchemaFor[nested],
	} {
		if _, err := derive(); err == nil {
			t.Fatal("schema published values its typed codec cannot consume")
		}
	}
	if _, err := frame.NewMethod[struct{}, nullable](frame.MethodConfig{Name: "read", Kind: frame.Query}); err == nil {
		t.Fatal("unsupported output type published")
	}
	if _, err := frame.NewStreamingMethod[struct{}, nullable, bool](frame.MethodConfig{Name: "read", Kind: frame.Query}); err == nil {
		t.Fatal("unsupported stream type published")
	}
}

func TestTypedSchemaKeepsOmissionOpaqueNullAndNarrowingConstraints(t *testing.T) {
	type input struct {
		Name    *string `json:"name,omitzero"`
		Payload any     `json:"payload"`
		Count   int     `json:"count,omitzero" jsonschema:"required,minimum=1"`
	}
	rawSchema, err := value.SchemaFor[input]()
	testcheck.NoError(t, err)
	schema, err := value.AdmitSchema(rawSchema)
	testcheck.NoError(t, err)
	raw := jsontext.Value(`{"payload":null,"count":1.0}`)
	testcheck.NoError(t, schema.Validate(raw))
	var decoded input
	if err := value.DecodeValue(raw, &decoded, "input"); err != nil || decoded.Payload != nil || decoded.Count != 1 || decoded.Name != nil {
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
	if err := value.ValidateType(opaque); err == nil {
		t.Fatal("nullable tag created a second nullability declaration")
	}
}

func TestTypedSchemaPreservesOpaqueJSONNull(t *testing.T) {
	type input struct {
		Payload value.JSON `json:"payload"`
	}
	rawSchema, err := value.SchemaFor[input]()
	testcheck.NoError(t, err)
	schema, err := value.AdmitSchema(rawSchema)
	testcheck.NoError(t, err)
	raw := jsontext.Value(`{"payload":null}`)
	testcheck.NoError(t, schema.Validate(raw))
	var decoded input
	if err := value.DecodeValue(raw, &decoded, "input"); err != nil || decoded.Payload.String() != "null" {
		t.Fatalf("opaque JSON lost null: %s, %v", decoded.Payload.String(), err)
	}
}

func TestTypedSchemaRefusesImplicitNarrowerCodecs(t *testing.T) {
	for _, derive := range []func() ([]byte, error){
		value.SchemaFor[[]byte],
		value.SchemaFor[map[string][]byte],
		value.SchemaFor[time.Time],
		value.SchemaFor[*time.Time],
		value.SchemaFor[float32],
		value.SchemaFor[float64],
	} {
		if _, err := derive(); err == nil {
			t.Fatal("implicit codec published a broader wire contract")
		}
	}
}

func TestTypedSchemaDoesNotInterpretAnnotationTextAsShape(t *testing.T) {
	type input struct {
		Name string `json:"name" jsonschema:"description=literal\\,type=number\\,nullable"`
	}
	if _, err := value.SchemaFor[input](); err != nil {
		t.Fatalf("annotation text changed field admission: %v", err)
	}
}

func TestTypedSchemaRejectsRedundantOpaqueNullModifiers(t *testing.T) {
	type input struct {
		Payload value.JSON `json:"payload" jsonschema:"nullable"`
	}
	if _, err := value.SchemaFor[input](); err == nil {
		t.Fatal("redundant nullable branch published a schema that rejects null")
	}
}

func TestShapeAdmitsEachMemberOnce(t *testing.T) {
	shape := value.Shape{Required: []string{"id", "method"}, Optional: []string{"params"}}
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
			document, err := value.ParseJSON(test.Schema)
			if err != nil || document.Digest().String() != test.Digest {
				t.Fatalf("canonical schema identity changed: %v", err)
			}
			schema, err := value.AdmitSchema(test.Schema)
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
				if err := schema.Validate(sample); !value.IsSchemaMismatch(err) {
					t.Errorf("expected schema mismatch for %s, got %v", sample, err)
				}
			}
		})
	}
}

func TestSchemaProfileEditsStayWithItsCaller(t *testing.T) {
	profile := value.ProfileSchema()
	delete(profile.Keywords, value.KeywordNot)
	profile.Keywords["custom"] = value.SchemaKeyword{}
	profile.Types[0] = value.SchemaTypeString

	not, known := value.LookupSchemaKeyword(value.KeywordNot)
	if !known || not.Children != value.SchemaChildrenSchema || not.Edge != value.SchemaEdgeSame {
		t.Fatal("profile edit changed not traversal")
	}
	if _, known := value.LookupSchemaKeyword("custom"); known || value.ProfileSchema().Types[0] != value.SchemaTypeNull {
		t.Fatal("profile edit changed the portable dialect")
	}
	schema, err := value.AdmitSchema([]byte(`{"not":{"type":"string"}}`))
	if err != nil || schema.Validate([]byte(`"text"`)) == nil {
		t.Fatalf("profile edit changed schema admission: %v", err)
	}
}
