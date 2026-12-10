package value

import (
	jsonv1 "encoding/json"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"reflect"
	"slices"
	"strconv"
	"strings"
)

// Decode into a fresh value so a refused shape cannot partially change its owner.
func DecodeValue(raw jsontext.Value, dst any, path string) error {
	destination := reflect.ValueOf(dst)
	if !destination.IsValid() || destination.Kind() != reflect.Pointer || destination.IsNil() {
		return fmt.Errorf("%s: destination must be a non-nil pointer", path)
	}
	target := destination.Type().Elem()
	shapes, err := admitTypes(target)
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	if err := validateDocument(raw, shapes, target); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	value := reflect.New(target)
	if err := json.Unmarshal(raw, value.Interface(), json.RejectUnknownMembers(true), numberDecoding); err != nil {
		return fmt.Errorf("decode %s: %w", path, err)
	}
	destination.Elem().Set(value.Elem())
	return nil
}

// ShapeError keeps an authored field address available to protocol error projection.
type ShapeError struct {
	Field  string
	Detail string
}

func (e *ShapeError) Error() string {
	return e.Field + " " + e.Detail
}

// shapeValidator admits the complete declared wire model in one token pass
// before any codec can run. A codec's private representation cannot waive a
// sibling's presence or its own model. The path is rendered only for a refusal.
type shapeValidator struct {
	decoder *jsontext.Decoder
	shapes  typeShapes
	path    []byte
}

func validateDocument(raw jsontext.Value, shapes typeShapes, target reflect.Type) error {
	document := openDocument(raw)
	defer document.close()
	v := shapeValidator{decoder: &document.Decoder, shapes: shapes}
	if err := v.validate(target); err != nil {
		return err
	}
	if _, err := v.decoder.ReadToken(); err != io.EOF {
		if err == nil {
			err = errors.New("one complete JSON value is required")
		}
		return v.decodeError(err)
	}
	return nil
}

func (v *shapeValidator) validate(target reflect.Type) error {
	shape := v.shapes[target]
	model := shape.model
	if model.Kind() == reflect.Interface {
		return v.skip()
	}
	kind := v.decoder.PeekKind()
	if kind == 0 {
		// PeekKind reports malformed or truncated input as kind 0.
		_, err := v.decoder.ReadToken()
		return v.decodeError(err)
	}
	if kind == 'n' {
		return v.refuse("must not be null")
	}
	if model == reflect.TypeFor[jsonv1.Number]() {
		if kind != '0' {
			return v.refuse("must be a number")
		}
		return v.skip()
	}
	if codec, standard := standardCodecs[model]; standard {
		if !strings.ContainsRune(codec.kinds, rune(kind)) {
			return v.refuse(codec.detail)
		}
		return v.skip()
	}
	if byteSequence(model) {
		return v.native(kind == '"', model, "must be base64 text")
	}
	switch model.Kind() {
	case reflect.Struct:
		return v.object(shape.fields)
	case reflect.Slice, reflect.Array:
		return v.sequence(model)
	case reflect.Map:
		return v.mapping(model.Elem())
	case reflect.String:
		return v.text(kind, shape.enumeration)
	case reflect.Bool:
		if kind != 't' && kind != 'f' {
			return v.refuse("must be a boolean")
		}
		return v.skip()
	case reflect.Float32, reflect.Float64:
		return v.native(kind == '0', model, "must be a number within "+model.Kind().String()+" range")
	default:
		return v.integer(kind, model)
	}
}

func (v *shapeValidator) object(fields []Field) error {
	if err := v.open('{', "must be an object"); err != nil {
		return err
	}
	present := make([]bool, len(fields))
	for v.decoder.PeekKind() == '"' {
		name, err := v.decoder.ReadToken()
		if err != nil {
			return v.decodeError(err)
		}
		member := name.String()
		index := slices.IndexFunc(fields, func(field Field) bool { return field.Name == member })
		mark := v.enterField(member)
		if index < 0 {
			return v.refuse("is not a declared field")
		}
		present[index] = true
		if err := v.validate(fields[index].Type); err != nil {
			return err
		}
		v.path = v.path[:mark]
	}
	if err := v.close(); err != nil {
		return err
	}
	for index, field := range fields {
		if !present[index] && !field.Optional {
			v.enterField(field.Name)
			return v.refuse("is required")
		}
	}
	return nil
}

func (v *shapeValidator) sequence(target reflect.Type) error {
	if err := v.open('[', "must be an array"); err != nil {
		return err
	}
	fixed := target.Kind() == reflect.Array
	count := 0
	for ; v.decoder.PeekKind() != ']'; count++ {
		if fixed && count == target.Len() {
			return v.refuse(fmt.Sprintf("must contain exactly %d values", target.Len()))
		}
		mark := len(v.path)
		v.path = strconv.AppendInt(append(v.path, '['), int64(count), 10)
		v.path = append(v.path, ']')
		if err := v.validate(target.Elem()); err != nil {
			return err
		}
		v.path = v.path[:mark]
	}
	if err := v.close(); err != nil {
		return err
	}
	if fixed && count != target.Len() {
		return v.refuse(fmt.Sprintf("must contain exactly %d values", target.Len()))
	}
	return nil
}

func (v *shapeValidator) mapping(element reflect.Type) error {
	if err := v.open('{', "must be an object"); err != nil {
		return err
	}
	for v.decoder.PeekKind() == '"' {
		key, err := v.decoder.ReadToken()
		if err != nil {
			return v.decodeError(err)
		}
		mark := len(v.path)
		v.path = appendMapKey(v.path, key.String())
		if err := v.validate(element); err != nil {
			return err
		}
		v.path = v.path[:mark]
	}
	return v.close()
}

func (v *shapeValidator) text(kind jsontext.Kind, enumeration *StringEnum) error {
	if kind != '"' {
		return v.refuse("must be a string")
	}
	if enumeration == nil {
		return v.skip()
	}
	token, err := v.decoder.ReadToken()
	if err != nil {
		return v.decodeError(err)
	}
	if !enumeration.contains(token.String()) {
		return v.refuse("is not a declared enum value")
	}
	return nil
}

// integer applies the machine-integer decoding every Frame codec uses, so an
// out-of-range or fractional number is refused before a sibling codec runs.
func (v *shapeValidator) integer(kind jsontext.Kind, model reflect.Type) error {
	if kind != '0' {
		return v.refuse("must be an integer")
	}
	raw, err := v.decoder.ReadValue()
	if err != nil {
		return v.decodeError(err)
	}
	if setInteger(reflect.New(model).Elem(), string(raw)) != nil {
		return v.refuse(fmt.Sprintf("must be an integer within %s range", model.Kind()))
	}
	return nil
}

// native applies the standard codec of a model without a custom decoder, so a
// value it would refuse is refused before a sibling codec runs.
func (v *shapeValidator) native(admitted bool, model reflect.Type, detail string) error {
	if !admitted {
		return v.refuse(detail)
	}
	raw, err := v.decoder.ReadValue()
	if err != nil {
		return v.decodeError(err)
	}
	if json.Unmarshal(raw, reflect.New(model).Interface()) != nil {
		return v.refuse(detail)
	}
	return nil
}

func (v *shapeValidator) open(want jsontext.Kind, detail string) error {
	if v.decoder.PeekKind() != want {
		return v.refuse(detail)
	}
	_, err := v.decoder.ReadToken()
	return v.decodeError(err)
}

func (v *shapeValidator) close() error {
	_, err := v.decoder.ReadToken()
	return v.decodeError(err)
}

func (v *shapeValidator) skip() error { return v.decodeError(v.decoder.SkipValue()) }

// enterField appends one member segment and returns the parent path length.
func (v *shapeValidator) enterField(name string) int {
	mark := len(v.path)
	if mark != 0 {
		v.path = append(v.path, '.')
	}
	v.path = append(v.path, name...)
	return mark
}

func (v *shapeValidator) refuse(detail string) error {
	return &ShapeError{Field: string(v.path), Detail: detail}
}

func (v *shapeValidator) decodeError(err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("decode %s: %w", v.path, err)
}

// MapPath quotes property names so a map key cannot alias a nested field path.
func MapPath(parent, key string) string {
	return string(appendMapKey([]byte(parent), key))
}

func appendMapKey(path []byte, key string) []byte {
	return append(strconv.AppendQuote(append(path, '['), key), ']')
}
