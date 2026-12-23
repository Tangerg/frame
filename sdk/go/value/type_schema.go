package value

import (
	"reflect"

	"github.com/Tangerg/scope/jsonschema"
)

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
