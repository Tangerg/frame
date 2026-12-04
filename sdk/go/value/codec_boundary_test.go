package value_test

import (
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"errors"
	"reflect"
	"slices"
	"testing"

	"github.com/Tangerg/frame/sdk/go/value"
)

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
		if got, want := value.Fields(target), value.Fields(record); !slices.Equal(got, want) {
			t.Errorf("fields of %s = %v, want %v", target, got, want)
		}
	}
	if fields := value.Fields(reflect.TypeFor[value.Digest]()); len(fields) != 0 {
		t.Errorf("string-encoded digest has object members: %v", fields)
	}
}

func TestDecodeValueUsesThePublishedEnumVocabulary(t *testing.T) {
	descriptor, err := value.SchemaFor[boundaryPhase]()
	if err != nil {
		t.Fatal(err)
	}
	schema, err := value.AdmitSchema(descriptor)
	if err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{`"invented"`, `""`, `null`, `42`} {
		if err := schema.Validate([]byte(raw)); err == nil {
			t.Fatalf("published vocabulary admitted %s", raw)
		}
		phase := boundaryPhase("ready")
		if err := value.DecodeValue(jsontext.Value(raw), &phase, "phase"); err == nil || phase != "ready" {
			t.Errorf("typed decoding contradicted the original enum for %s: %q, %v", raw, phase, err)
		}
	}
	for _, raw := range []string{`"draft"`, `"ready"`} {
		var phase boundaryPhase
		if err := value.DecodeValue(jsontext.Value(raw), &phase, "phase"); err != nil {
			t.Fatal(err)
		}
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
			err := value.DecodeValue(jsontext.Value(raw), &original, "record")
			if err == nil || errors.Is(err, errBoundaryCodec) || original.original != "preserved" {
				t.Fatalf("invalid wire model reached its codec or changed its owner: %#v, %v", original, err)
			}
		})
	}
	original := boundaryCodec{original: "preserved"}
	if err := value.DecodeValue(jsontext.Value(boundaryRecordJSON), &original, "record"); !errors.Is(err, errBoundaryCodec) || original.original != "preserved" {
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
		if err := value.DecodeValue(jsontext.Value(raw), &decoded, "request"); err == nil || errors.Is(err, errBoundaryCodec) {
			t.Errorf("incomplete sibling shape reached its first codec: %s, %v", raw, err)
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

type observedDigest struct{ value.Digest }

var digestModelReads int

func (d observedDigest) JSONSchemaModel() any {
	digestModelReads++
	return d.Digest.JSONSchemaModel()
}

func TestDecodeReadsTypeDeclarationsIndependentlyOfArrayLength(t *testing.T) {
	digest := value.Hash([]byte("release"))
	for _, n := range []int{1, 32} {
		raw, err := json.Marshal(slices.Repeat([]value.Digest{digest}, n))
		if err != nil {
			t.Fatal(err)
		}
		var decoded []observedDigest
		digestModelReads = 0
		if err := value.DecodeValue(raw, &decoded, "releases"); err != nil {
			t.Fatal(err)
		}
		if len(decoded) != n || slices.ContainsFunc(decoded, func(d observedDigest) bool { return d.Digest != digest }) {
			t.Fatalf("decoded release digests: %v", decoded)
		}
		if digestModelReads != 1 {
			t.Errorf("read the same type declaration %d times for %d digests", digestModelReads, n)
		}
	}
}

func checkComposedEnum[T any](t *testing.T) {
	t.Helper()
	descriptor, err := value.SchemaFor[T]()
	if err != nil {
		t.Fatal(err)
	}
	schema, err := value.AdmitSchema(descriptor)
	if err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{`"ready"`, `"draft"`, `"closed"`, `"invented"`} {
		var decoded T
		admitted := raw == `"ready"`
		if got := schema.Validate([]byte(raw)) == nil; got != admitted {
			t.Errorf("published model intersection for %s = %v", raw, got)
		}
		if got := value.DecodeValue(jsontext.Value(raw), &decoded, "phase") == nil; got != admitted {
			t.Errorf("decoded model intersection for %s = %v", raw, got)
		}
	}
}

func TestCodecCompositionPreservesEveryOwnedVocabulary(t *testing.T) {
	t.Run("narrowed model", checkComposedEnum[narrowedPhase])
	t.Run("composed model", checkComposedEnum[wrappedPhase])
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
		if err := value.ValidateType(source); err == nil {
			t.Errorf("invalid enum declaration %s was admitted", source)
		}
	}
	t.Run("empty published enum", rejectLossyType[emptyPhase])
}

func FuzzDecodeValueAgreesWithItsDeclaredModel(f *testing.F) {
	descriptor, err := value.SchemaFor[boundaryCodec]()
	if err != nil {
		f.Fatal(err)
	}
	schema, err := value.AdmitSchema(descriptor)
	if err != nil {
		f.Fatal(err)
	}
	for _, seed := range []string{boundaryRecordJSON, `{}`, `null`, `{"phase":"invented"}`, `{"id":"kept","phase":"draft","items":["item"],"pair":[false,true],"count":-128}`} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, raw []byte) {
		schemaErr := schema.Validate(raw)
		// Transport profile budgets are separate from the declared value shape.
		if errors.Is(schemaErr, value.ErrLimit) {
			return
		}
		var decoded boundaryCodec
		decodeErr := value.DecodeValue(jsontext.Value(raw), &decoded, "record")
		if errors.Is(decodeErr, errBoundaryCodec) != (schemaErr == nil) {
			t.Fatalf("wire model and codec admission disagree for %s: schema=%v, decode=%v", raw, schemaErr, decodeErr)
		}
	})
}
