package value

import (
	"bytes"
	"testing"

	"github.com/Tangerg/scope/core/jsonschema"
)

type publishedRow struct {
	Text string `json:"text"`
}

func TestPublishedGoSchemaKeepsScopeDefinitionIdentity(t *testing.T) {
	raw, err := SchemaFor[[]publishedRow]()
	if err != nil {
		t.Fatal(err)
	}
	model, err := jsonschema.For[[]publishedRow]()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(raw, model.JSON()) {
		t.Fatal("type projection rewrote the published schema")
	}
}
