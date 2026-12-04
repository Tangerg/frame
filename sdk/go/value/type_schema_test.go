package value

import (
	"bytes"
	"testing"

	"github.com/Tangerg/scope/jsonschema"

	"github.com/Tangerg/frame/internal/testcheck"
)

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
