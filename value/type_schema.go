package value

import (
	"reflect"

	"github.com/Tangerg/scope/core/jsonschema"
)

// SchemaFor admits the Go codec and preserves the reflector's published schema.
func SchemaFor[T any]() ([]byte, error) {
	if err := ValidateType(reflect.TypeFor[T]()); err != nil {
		return nil, err
	}
	schema, err := jsonschema.For[T]()
	if err != nil {
		return nil, err
	}
	raw := schema.JSON()
	if err := CheckDescriptor(raw); err != nil {
		return nil, err
	}
	return raw, nil
}
