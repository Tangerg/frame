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

// ValidateType refuses a Go type that has no single portable JSON shape.
func ValidateType(target reflect.Type) error {
	_, err := admitTypes(target)
	return err
}

type typeShape struct {
	codecShape
	fields []Field
	byName map[string]int
}

type wireModel struct {
	shapes  map[reflect.Type]typeShape
	numbers json.Options
}

var admittedTypes sync.Map

func admitTypes(target reflect.Type) (*wireModel, error) {
	if admitted, ok := admittedTypes.Load(target); ok {
		return admitted.(*wireModel), nil
	}
	wire := &wireModel{shapes: make(map[reflect.Type]typeShape), numbers: builtinNumbers}
	if err := wire.admit(target); err != nil {
		return nil, err
	}
	admitted, _ := admittedTypes.LoadOrStore(target, wire)
	return admitted.(*wireModel), nil
}

func (wire *wireModel) admit(target reflect.Type) error {
	if _, seen := wire.shapes[target]; seen {
		return nil
	}
	encoding, err := encodingChain{}.resolve(target)
	if err != nil {
		return err
	}
	if needsDynamicNumbers(target) {
		wire.numbers = dynamicNumbers
	}
	model := encoding.model
	shape := typeShape{codecShape: encoding}
	if _, standard := standardCodecs[model]; standard || byteSequence(model) {
		wire.shapes[target] = shape
		return nil
	}
	if model.Kind() == reflect.Struct {
		shape.byName = make(map[string]int, model.NumField())
		selectors := make(map[string]bool, model.NumField())
		if err := shape.addFields(model, make(map[reflect.Type]bool), selectors); err != nil {
			return err
		}
	}
	wire.shapes[target] = shape
	switch model.Kind() {
	case reflect.Slice, reflect.Array:
		if model.Elem().Kind() == reflect.Uint8 {
			return fmt.Errorf("value: %s could be text or an array of numbers; use []byte or another element type", model)
		}
		return wire.admit(model.Elem())
	case reflect.Map:
		key := model.Key()
		if key.Kind() != reflect.String {
			return fmt.Errorf("value: the keys of %s must be strings", model)
		}
		if encoderFor(key) != noCodec || decoderFor(key) != noCodec ||
			reflect.PointerTo(key).Implements(reflect.TypeFor[stringEnumerator]()) {
			return fmt.Errorf("value: the keys of %s must be plain strings without a marshaler or an enum", model)
		}
		return wire.admit(model.Elem())
	case reflect.Struct:
		for _, field := range shape.fields {
			if err := wire.admit(field.Type); err != nil {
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
		return fmt.Errorf("value: %s has no JSON form", model)
	}
}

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

func (s *typeShape) addFields(owner reflect.Type, visiting map[reflect.Type]bool, selectors map[string]bool) error {
	if visiting[owner] {
		return fmt.Errorf("value: %s embeds itself", owner)
	}
	visiting[owner] = true
	defer delete(visiting, owner)
	hasDeclaration := owner.NumField() == 0
	for field := range owner.Fields() {
		name, options, err := parseFieldTag(field)
		if err != nil {
			return fmt.Errorf("value: field %s.%s: %w", owner, field.Name, err)
		}
		hasDeclaration = hasDeclaration || options.ignored || options.embedded || name != ""
		switch {
		case options.embedded:
			embedded, err := embeddedType(owner, field)
			if err != nil {
				return err
			}
			if err := s.addFields(embedded, visiting, selectors); err != nil {
				return err
			}
		case name != "":
			if _, duplicate := s.byName[name]; duplicate || selectors[field.Name] {
				return fmt.Errorf("value: field %s.%s has the same name as another field", owner, field.Name)
			}
			selectors[field.Name] = true
			s.byName[name] = len(s.fields)
			s.fields = append(s.fields, Field{Name: name, Type: field.Type, GoName: field.Name, Optional: options.omitEmpty || options.omitZero})
		}
	}
	if !hasDeclaration {
		return fmt.Errorf(`value: %s has no exported fields; give it a marshaler, or tag its fields json:"-"`, owner)
	}
	return nil
}

func embeddedType(owner reflect.Type, field reflect.StructField) (reflect.Type, error) {
	embedded := field.Type
	if embedded.Kind() == reflect.Pointer {
		if !field.IsExported() {
			return nil, fmt.Errorf("value: field %s.%s: a pointer to an unexported struct cannot be embedded", owner, field.Name)
		}
		embedded = embedded.Elem()
	}
	if embedded.Kind() != reflect.Struct || encoderFor(embedded) != noCodec || decoderFor(embedded) != noCodec {
		return nil, fmt.Errorf("value: field %s.%s: only a struct without a marshaler can be embedded", owner, field.Name)
	}
	return embedded, nil
}
