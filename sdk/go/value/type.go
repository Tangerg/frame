package value

import (
	"encoding"
	jsonv1 "encoding/json"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"fmt"
	"reflect"
	"sync"
)

// Generated projections cannot reproduce shadowing or custom field encodings.
// Admit one explicit declaration before any consumer walks its field graph.
func ValidateType(target reflect.Type) error {
	_, err := admitTypes(target)
	return err
}

type typeShape struct {
	Encoding
	fields []Field
}

// A declaration is frozen for one admission. Recursive fields can refer to a
// shape as soon as its model is known.
type typeShapes map[reflect.Type]typeShape

// A Go type's declarations are fixed for the life of the process, so its
// admitted shapes are derived once and then only read.
var admittedTypes sync.Map // reflect.Type -> typeShapes

func admitTypes(target reflect.Type) (typeShapes, error) {
	if admitted, ok := admittedTypes.Load(target); ok {
		return admitted.(typeShapes), nil
	}
	shapes := make(typeShapes)
	if err := shapes.admit(target); err != nil {
		return nil, err
	}
	admitted, _ := admittedTypes.LoadOrStore(target, shapes)
	return admitted.(typeShapes), nil
}

func (shapes typeShapes) admit(target reflect.Type) error {
	if _, seen := shapes[target]; seen {
		return nil
	}
	encoding, err := encodingChain{}.resolve(target)
	if err != nil {
		return err
	}
	model := encoding.Model
	shape := typeShape{Encoding: encoding}
	if _, standard := standardCodecs[model]; standard || byteSequence(model) {
		shapes[target] = shape
		return nil
	}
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
		if encoderFor(key) != noCodec || decoderFor(key) != noCodec ||
			reflect.PointerTo(key).Implements(reflect.TypeFor[stringEnumerator]()) {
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
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64,
		reflect.Float32, reflect.Float64:
		return nil
	default:
		return fmt.Errorf("value: unsupported value type %s", model)
	}
}

// byteSequence is the standard base64 text encoding/json/v2 gives a sequence
// of plain bytes. A named element type keeps the array encoding a schema
// derives for it, so it needs an explicit codec.
func byteSequence(model reflect.Type) bool {
	return (model.Kind() == reflect.Slice || model.Kind() == reflect.Array) && model.Elem() == reflect.TypeFor[byte]()
}

func opaqueType(target reflect.Type) bool {
	return target == reflect.TypeFor[jsontext.Value]() || target == reflect.TypeFor[jsonv1.RawMessage]() || target.Kind() == reflect.Interface
}

type codecKind uint8

const (
	noCodec codecKind = iota
	textCodec
	jsonCodec
)

// For a concrete non-pointer type, the pointer method set includes both receiver forms.
// A JSON method takes precedence over a text method in the same direction.
func encoderFor(target reflect.Type) codecKind {
	methods := reflect.PointerTo(target)
	switch {
	case methods.Implements(reflect.TypeFor[json.Marshaler]()), methods.Implements(reflect.TypeFor[json.MarshalerTo]()):
		return jsonCodec
	case methods.Implements(reflect.TypeFor[encoding.TextMarshaler]()), methods.Implements(reflect.TypeFor[encoding.TextAppender]()):
		return textCodec
	default:
		return noCodec
	}
}

func decoderFor(target reflect.Type) codecKind {
	methods := reflect.PointerTo(target)
	switch {
	case methods.Implements(reflect.TypeFor[json.Unmarshaler]()), methods.Implements(reflect.TypeFor[json.UnmarshalerFrom]()):
		return jsonCodec
	case methods.Implements(reflect.TypeFor[encoding.TextUnmarshaler]()):
		return textCodec
	default:
		return noCodec
	}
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
	if embedded.Kind() != reflect.Struct || encoderFor(embedded) != noCodec || decoderFor(embedded) != noCodec {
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
