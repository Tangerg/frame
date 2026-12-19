package value

import (
	jsonv1 "encoding/json"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"
)

// Decode into a fresh value so a refused shape cannot partially change its owner.
func DecodeValue(raw jsontext.Value, dst any, path string) error {
	destination := reflect.ValueOf(dst)
	if !destination.IsValid() || destination.Kind() != reflect.Pointer || destination.IsNil() {
		return fmt.Errorf("%s: destination must be a non-nil pointer", path)
	}
	target := destination.Type().Elem()
	wire, err := admitTypes(target)
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	if err := wire.validateDocument(raw, target); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	value := reflect.New(target)
	if err := json.Unmarshal(raw, value.Interface(), json.RejectUnknownMembers(true), wire.numbers); err != nil {
		return fmt.Errorf("decode %s: %w", path, err)
	}
	destination.Elem().Set(value.Elem())
	return nil
}

// ShapeError addresses the refused member by its RFC 6901 pointer.
// An empty pointer refers to the whole document.
type ShapeError struct {
	JSONPointer jsontext.Pointer
	Detail      string
}

func (e *ShapeError) Error() string {
	if e.JSONPointer == "" {
		return e.Detail
	}
	return fmt.Sprintf("at %q: %s", e.JSONPointer, e.Detail)
}

// The entire shape must pass before a custom codec can run. Reading each
// token before checking it leaves the decoder at the exact refused value.
type shapeValidator struct {
	decoder *jsontext.Decoder
	shapes  map[reflect.Type]typeShape
}

func (wire *wireModel) validateDocument(raw jsontext.Value, target reflect.Type) error {
	document := openDocument(raw)
	defer document.close()
	v := shapeValidator{decoder: &document.Decoder, shapes: wire.shapes}
	if err := v.validate(wire.shapes[target]); err != nil {
		return err
	}
	_, err := v.decoder.ReadToken()
	if err == io.EOF {
		return nil
	}
	if err == nil {
		return errors.New("one complete JSON value is required")
	}
	return err
}

func (v *shapeValidator) refuse(detail string) error {
	return &ShapeError{JSONPointer: v.decoder.StackPointer(), Detail: detail}
}

func (v *shapeValidator) validate(shape typeShape) error {
	model := shape.model
	if model.Kind() == reflect.Interface {
		return v.decoder.SkipValue()
	}
	if codec, standard := standardCodecs[model]; standard {
		raw, err := v.decoder.ReadValue()
		if err != nil {
			return err
		}
		if !strings.ContainsRune(codec.kinds, rune(raw.Kind())) {
			return v.refuse(codec.detail)
		}
		return nil
	}
	if byteSequence(model) {
		raw, err := v.decoder.ReadValue()
		if err != nil {
			return err
		}
		if raw.Kind() != '"' || json.Unmarshal(raw, reflect.New(model).Interface()) != nil {
			return v.refuse("must be base64 text")
		}
		return nil
	}
	token, err := v.decoder.ReadToken()
	if err != nil {
		return err
	}
	kind := token.Kind()
	if kind == 'n' {
		return v.refuse("must not be null")
	}
	switch model.Kind() {
	case reflect.Struct:
		if kind != '{' {
			return v.refuse("must be an object")
		}
		return v.object(shape)
	case reflect.Slice, reflect.Array:
		if kind != '[' {
			return v.refuse("must be an array")
		}
		return v.sequence(model)
	case reflect.Map:
		if kind != '{' {
			return v.refuse("must be an object")
		}
		return v.mapping(v.shapes[model.Elem()])
	case reflect.String:
		if model == reflect.TypeFor[jsonv1.Number]() {
			if kind != '0' {
				return v.refuse("must be a number")
			}
			return nil
		}
		if kind != '"' {
			return v.refuse("must be a string")
		}
		if shape.enum != nil {
			if _, declared := shape.enum[token.String()]; !declared {
				return v.refuse("is not a declared enum value")
			}
		}
	case reflect.Bool:
		if kind != 't' && kind != 'f' {
			return v.refuse("must be a boolean")
		}
	case reflect.Float32, reflect.Float64:
		if kind != '0' {
			return v.refuse("must be a number")
		}
		if model.Kind() == reflect.Float32 {
			_, err = token.Float32()
		} else {
			_, err = token.Float()
		}
		if err != nil {
			return v.refuse(fmt.Sprintf("must be a number within %s range", model.Kind()))
		}
	default:
		if kind != '0' {
			return v.refuse("must be an integer")
		}
		if _, err := integerBits(model, token.String()); err != nil {
			return v.refuse(fmt.Sprintf("must be an integer within %s range", model.Kind()))
		}
	}
	return nil
}

func (v *shapeValidator) object(shape typeShape) error {
	present := make([]bool, len(shape.fields))
	for {
		name, err := v.decoder.ReadToken()
		if err != nil {
			return err
		}
		if name.Kind() == '}' {
			break
		}
		index, declared := shape.byName[name.String()]
		if !declared {
			return v.refuse("is not a declared field")
		}
		present[index] = true
		if err := v.validate(v.shapes[shape.fields[index].Type]); err != nil {
			return err
		}
	}
	for index, field := range shape.fields {
		if !present[index] && !field.Optional {
			return &ShapeError{JSONPointer: v.decoder.StackPointer().AppendToken(field.Name), Detail: "is required"}
		}
	}
	return nil
}

func (v *shapeValidator) sequence(target reflect.Type) error {
	element := v.shapes[target.Elem()]
	fixed := target.Kind() == reflect.Array
	count := 0
	for ; v.decoder.PeekKind() != ']'; count++ {
		if fixed && count == target.Len() {
			if _, err := v.decoder.ReadToken(); err != nil {
				return err
			}
			return &ShapeError{JSONPointer: v.decoder.StackPointer().Parent(), Detail: fmt.Sprintf("must contain exactly %d values", count)}
		}
		if err := v.validate(element); err != nil {
			return err
		}
	}
	if _, err := v.decoder.ReadToken(); err != nil {
		return err
	}
	if fixed && count != target.Len() {
		return v.refuse(fmt.Sprintf("must contain exactly %d values", target.Len()))
	}
	return nil
}

func (v *shapeValidator) mapping(element typeShape) error {
	for {
		key, err := v.decoder.ReadToken()
		if err != nil || key.Kind() == '}' {
			return err
		}
		if err := v.validate(element); err != nil {
			return err
		}
	}
}
