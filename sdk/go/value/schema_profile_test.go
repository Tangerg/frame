package value_test

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go/value"
)

func TestSharedSchemaProfileCorpus(t *testing.T) {
	data, err := os.ReadFile("testdata/schema-profile.json")
	testcheck.NoError(t, err)
	var cases []struct {
		Name     string            `json:"name"`
		Schema   json.RawMessage   `json:"schema"`
		Admitted bool              `json:"admitted"`
		Digest   string            `json:"digest"`
		Accepts  []json.RawMessage `json:"accepts"`
		Rejects  []json.RawMessage `json:"rejects"`
	}
	testcheck.NoError(t, json.Unmarshal(data, &cases))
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
