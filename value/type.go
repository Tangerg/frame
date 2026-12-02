package value

import (
	"encoding"
	jsonv1 "encoding/json"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"fmt"
	"reflect"
)

// Generated projections cannot reproduce shadowing or custom field encodings.
// Admit one explicit declaration before any consumer walks its field graph.
func ValidateType(target reflect.Type) error {
	_, err := admitTypes(target)
	return err
}

type typeShape struct {
	wireEncoding
	fields []Field
}

// A declaration is frozen for one admission. Recursive fields can refer to a
// shape as soon as its model is known.
type typeShapes map[reflect.Type]typeShape

func admitTypes(target reflect.Type) (typeShapes, error) {
	shapes := make(typeShapes)
	if err := shapes.admit(target); err != nil {
		return nil, err
	}
	return shapes, nil
}

func (shapes typeShapes) admit(target reflect.Type) error {
	if _, seen := shapes[target]; seen {
		return nil
	}
	encoding, err := encodingOf(target)
	if err != nil {
		return err
	}
	model := encoding.model
	shape := typeShape{wireEncoding: encoding}
	if model.Kind() == reflect.Struct {
		shape.fields, err = declaredFields(model, make(map[reflect.Type]bool))
		if err != nil {
			return err
		}
	}
	shapes[target] = shape
	switch model.Kind() {
	case reflect.Slice, reflect.Array:
		if model.Elem().Kind() == reflect.Uint8 {
			return fmt.Errorf("value: %s requires an explicit string or array encoding", model)
		}
		return shapes.admit(model.Elem())
	case reflect.Map:
		key := model.Key()
		if key.Kind() != reflect.String {
			return fmt.Errorf("value: %s requires string object keys", model)
		}
		if customEncoder(key) || customDecoder(key) ||
			key.Implements(reflect.TypeFor[stringEnumerator]()) || reflect.PointerTo(key).Implements(reflect.TypeFor[stringEnumerator]()) {
			return fmt.Errorf("value: %s requires string keys without custom codecs or enums", model)
		}
		return shapes.admit(model.Elem())
	case reflect.Struct:
		for _, field := range shape.fields {
			if err := shapes.admit(field.Type); err != nil {
				return fmt.Errorf("value: field %s.%s: %w", model, field.Name, err)
			}
		}
		return nil
	case reflect.Interface, reflect.Bool, reflect.String,
		reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return nil
	case reflect.Float32, reflect.Float64:
		return fmt.Errorf("value: %s cannot represent exact JSON numbers; use value.Number", model)
	default:
		return fmt.Errorf("value: unsupported value type %s", model)
	}
}

func opaqueType(target reflect.Type) bool {
	return target == reflect.TypeFor[jsontext.Value]() || target == reflect.TypeFor[jsonv1.RawMessage]() || target.Kind() == reflect.Interface
}

// Nullability belongs to the encoding model, including a custom codec's model.
// Field omission is admitted separately because a nil value may lose presence.
func AllowsNull(target reflect.Type) bool {
	encoding, err := encodingOf(target)
	return err == nil && encoding.model.Kind() == reflect.Interface
}

func customDecoder(target reflect.Type) bool {
	if jsonDecoder(target) {
		return true
	}
	return target.Implements(reflect.TypeFor[encoding.TextUnmarshaler]()) || reflect.PointerTo(target).Implements(reflect.TypeFor[encoding.TextUnmarshaler]())
}

func jsonDecoder(target reflect.Type) bool {
	for _, candidate := range []reflect.Type{target, reflect.PointerTo(target)} {
		if candidate.Implements(reflect.TypeFor[json.Unmarshaler]()) ||
			candidate.Implements(reflect.TypeFor[json.UnmarshalerFrom]()) {
			return true
		}
	}
	return false
}

func customEncoder(target reflect.Type) bool {
	if jsonEncoder(target) {
		return true
	}
	for _, candidate := range []reflect.Type{target, reflect.PointerTo(target)} {
		if candidate.Implements(reflect.TypeFor[encoding.TextMarshaler]()) ||
			candidate.Implements(reflect.TypeFor[encoding.TextAppender]()) {
			return true
		}
	}
	return false
}

func jsonEncoder(target reflect.Type) bool {
	for _, candidate := range []reflect.Type{target, reflect.PointerTo(target)} {
		if candidate.Implements(reflect.TypeFor[json.Marshaler]()) || candidate.Implements(reflect.TypeFor[json.MarshalerTo]()) {
			return true
		}
	}
	return false
}

func declaredFields(owner reflect.Type, visiting map[reflect.Type]bool) ([]Field, error) {
	if owner == nil || owner.Kind() != reflect.Struct {
		return nil, nil
	}
	if visiting[owner] {
		return nil, fmt.Errorf("value: recursive embedding of %s", owner)
	}
	visiting[owner] = true
	defer delete(visiting, owner)
	var fields []Field
	var hasJSONTag, hasJSONField bool
	for field := range owner.Fields() {
		_, tagged := field.Tag.Lookup("json")
		hasJSONTag = hasJSONTag || tagged
		name, options, err := parseFieldTag(field)
		if err != nil {
			return nil, fmt.Errorf("value: field %s.%s: %w", owner, field.Name, err)
		}
		hasJSONField = hasJSONField || options.embedded || name != ""
		switch {
		case options.embedded:
			children, err := embeddedFields(owner, field, visiting)
			if err != nil {
				return nil, err
			}
			fields = append(fields, children...)
		case name != "":
			fields = append(fields, Field{Name: name, Type: field.Type, GoName: field.Name, Optional: options.omitEmpty || options.omitZero})
		}
	}
	if owner.NumField() != 0 && !hasJSONTag && !hasJSONField {
		return nil, fmt.Errorf("value: %s has no encoded fields; use an explicit codec or ignore its fields", owner)
	}
	if err := uniqueFields(owner, fields); err != nil {
		return nil, err
	}
	return fields, nil
}

func embeddedFields(owner reflect.Type, field reflect.StructField, visiting map[reflect.Type]bool) ([]Field, error) {
	embedded := field.Type
	if embedded.Kind() == reflect.Pointer {
		// Fresh decoding cannot allocate through an unexported pointer field.
		if !field.IsExported() {
			return nil, fmt.Errorf("value: field %s.%s: embedded pointer must be exported", owner, field.Name)
		}
		embedded = embedded.Elem()
	}
	if embedded.Kind() != reflect.Struct || customEncoder(embedded) || customDecoder(embedded) {
		return nil, fmt.Errorf("value: field %s.%s: embedding requires a plain struct", owner, field.Name)
	}
	return declaredFields(embedded, visiting)
}

// uniqueFields refuses a wire name or Go selector reached twice: decoding and
// generated projections would otherwise pick different owners for it.
func uniqueFields(owner reflect.Type, fields []Field) error {
	names := make(map[string]bool, len(fields))
	selectors := make(map[string]bool, len(fields))
	for _, field := range fields {
		if names[field.Name] || selectors[field.GoName] {
			return fmt.Errorf("value: ambiguous field %s.%s", owner, field.Name)
		}
		names[field.Name], selectors[field.GoName] = true, true
	}
	return nil
}
