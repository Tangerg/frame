package value

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"unicode/utf8"
)

type Field struct {
	Name string
	Type reflect.Type

	GoName   string
	Optional bool
}

// Fields returns the JSON members of a portable type and panics for any other
// type.
func Fields(owner reflect.Type) []Field {
	wire, err := admitTypes(owner)
	if err != nil {
		panic(err)
	}
	return slices.Clone(wire.shapes[owner].fields)
}

type wireTagOptions struct {
	ignored   bool
	embedded  bool
	omitEmpty bool
	omitZero  bool
}

const (
	omitEmptyOption = "omitempty"
	omitZeroOption  = "omitzero"
)

func parseFieldTag(field reflect.StructField) (string, wireTagOptions, error) {
	tag, tagged := field.Tag.Lookup("json")
	if tag == "-" {
		return "", wireTagOptions{ignored: true}, nil
	}
	name, rest, hasOptions := strings.Cut(tag, ",")
	options := wireTagOptions{embedded: field.Anonymous && name == ""}
	if !field.IsExported() && !options.embedded {
		if tagged {
			return "", wireTagOptions{}, errors.New(`an unexported field can only have the tag json:"-"`)
		}
		return "", wireTagOptions{}, nil
	}
	if !utf8.ValidString(name) || strings.ContainsAny(name, "\\'\"`") {
		return "", wireTagOptions{}, fmt.Errorf("%q cannot be the name of a JSON member", name)
	}
	if hasOptions {
		if err := options.parseOmission(rest); err != nil {
			return "", wireTagOptions{}, err
		}
		if options.embedded {
			return "", wireTagOptions{}, errors.New("an embedded field cannot be omitempty or omitzero")
		}
	}
	if err := checkSchemaFieldShape(field); err != nil {
		return "", wireTagOptions{}, err
	}
	if options.omitZero && !options.omitEmpty && (field.Type.Kind() == reflect.Pointer || field.Type.Kind() == reflect.Interface) {
		encoding, err := encodingChain{}.resolve(field.Type)
		if err != nil {
			return "", wireTagOptions{}, err
		}
		if encoding.model.Kind() == reflect.Interface {
			return "", wireTagOptions{}, errors.New("omitzero would also omit the value null; use omitempty, or a type that is no pointer and no interface")
		}
	}
	if options.embedded {
		return "", options, nil
	}
	if name == "" {
		name = field.Name
	}
	return name, options, nil
}

const nullableSchemaOption = "nullable"

func checkSchemaFieldShape(field reflect.StructField) error {
	raw := field.Tag.Get("jsonschema")
	if first, _, _ := strings.Cut(raw, ","); first == "-" {
		return errors.New(`a member of the JSON cannot have the tag jsonschema:"-"`)
	}
	continued := false
	for tag := range strings.SplitSeq(raw, ",") {
		if !continued && tag == nullableSchemaOption {
			return errors.New("the jsonschema tag cannot set nullable, which follows from the type of the field")
		}
		name, _, hasValue := strings.Cut(tag, "=")
		if hasValue && !continued {
			switch name {
			case "type", "oneof_ref", "anyof_ref", "oneof_type", "anyof_type":
				return fmt.Errorf("the jsonschema tag cannot set %s, which follows from the type of the field", name)
			}
		}
		continued = strings.HasSuffix(tag, "\\")
	}
	return nil
}

func (options *wireTagOptions) parseOmission(raw string) error {
	for option := range strings.SplitSeq(raw, ",") {
		var duplicate bool
		switch option {
		case omitEmptyOption:
			duplicate, options.omitEmpty = options.omitEmpty, true
		case omitZeroOption:
			duplicate, options.omitZero = options.omitZero, true
		case "":
			return errors.New("the json tag has an empty option")
		default:
			return fmt.Errorf("the json tag has the option %q, which is not supported", option)
		}
		if duplicate {
			return fmt.Errorf("the json tag has the option %q twice", option)
		}
	}
	return nil
}

type Shape struct {
	Required []string `json:"required"`
	Optional []string `json:"optional"`
}

func ShapeOf(owner reflect.Type) Shape {
	shape := Shape{Required: []string{}, Optional: []string{}}
	for _, field := range Fields(owner) {
		if field.Optional {
			shape.Optional = append(shape.Optional, field.Name)
		} else {
			shape.Required = append(shape.Required, field.Name)
		}
	}
	return shape
}

func (s Shape) Admits(present []string) bool {
	required := 0
	for index, name := range present {
		if slices.Contains(present[:index], name) {
			return false
		}
		switch {
		case slices.Contains(s.Required, name):
			required++
		case !slices.Contains(s.Optional, name):
			return false
		}
	}
	return required == len(s.Required)
}
