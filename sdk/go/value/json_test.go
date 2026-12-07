package value

import (
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"errors"
	"strings"
	"testing"

	"github.com/Tangerg/frame/internal/testcheck"
)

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
	if a.String() != `{"a":{"a":1,"b":2},"z":"same"}` {
		t.Fatal("mutable projection changed admitted input")
	}
}

func TestNumericLexemesAndArrayOrderRemainExact(t *testing.T) {
	values := []string{`{"n":9007199254740992}`, `{"n":9007199254740993}`, `{"n":1}`, `{"n":1.0}`, `{"n":1e0}`, `{"n":-0}`, `{"n":0}`, `[1,2]`, `[2,1]`}
	seen := map[Digest]bool{}
	for _, value := range values {
		input, err := ParseJSON([]byte(value))
		testcheck.NoError(t, err)
		encoded, err := json.Marshal(input)
		if err != nil || string(encoded) != value || seen[input.Digest()] {
			t.Fatalf("exact input collapsed or changed: %s, %s, %v", value, encoded, err)
		}
		seen[input.Digest()] = true
		var restored JSON
		if err := json.Unmarshal(encoded, &restored); err != nil || restored != input {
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
	if _, err := json.Marshal(input); err == nil {
		t.Fatal("missing input encoded")
	}
	if _, err := EncodeJSON(jsontext.Value(`{"a":1,"a":2}`)); err == nil {
		t.Fatal("duplicate raw members admitted")
	}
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
	if err := (JSON{}).Decode(&decoded); err == nil {
		t.Error("absent JSON decoded")
	}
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
	if err := decoded.UnmarshalText([]byte(strings.ToUpper(digest.String()))); err == nil {
		t.Fatal("noncanonical digest text decoded")
	}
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
