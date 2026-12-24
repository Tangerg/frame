package value

import (
	jsonv1 "encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/Tangerg/scope/jsonschema"
)

type schemaModeler interface{ JSONSchemaModel() any }
type stringEnumerator interface{ JSONSchemaEnum() []string }

// Encoding describes how a portable type is encoded. A nil Enum is
// unrestricted. An empty Enum admits no value.
type Encoding struct {
	Model reflect.Type
	Enum  []string
}

func EncodingOf(target reflect.Type) (Encoding, error) {
	wire, err := admitTypes(target)
	if err != nil {
		return Encoding{}, err
	}
	shape := wire.shapes[target]
	return Encoding{Model: shape.model, Enum: shape.members()}, nil
}

type codecShape struct {
	model reflect.Type
	enum  map[string]int
}

func (s codecShape) members() []string {
	if s.enum == nil {
		return nil
	}
	members := make([]string, len(s.enum))
	for name, index := range s.enum {
		members[index] = name
	}
	return members
}

var encodings sync.Map

type encodingChain map[reflect.Type]bool

func (c encodingChain) resolve(target reflect.Type) (codecShape, error) {
	if target == nil {
		return codecShape{}, errors.New("value: the type is nil")
	}
	if cached, ok := encodings.Load(target); ok {
		return cached.(codecShape), nil
	}
	if c[target] {
		return codecShape{}, fmt.Errorf("value: the JSONSchemaModel of %s leads back to itself", target)
	}
	c[target] = true
	if target.Kind() == reflect.Pointer {
		return c.resolve(target.Elem())
	}
	encoding, err := c.model(target)
	if err != nil {
		return codecShape{}, err
	}
	if target.Implements(reflect.TypeFor[stringEnumerator]()) {
		if !stringModel(encoding.model) {
			return codecShape{}, fmt.Errorf("value: %s has a JSONSchemaEnum, so its JSON form must be a string", target)
		}
		encoding.enum, err = enumMembers(target, encoding.enum)
		if err != nil {
			return codecShape{}, err
		}
	} else if reflect.PointerTo(target).Implements(reflect.TypeFor[stringEnumerator]()) {
		return codecShape{}, fmt.Errorf("value: the JSONSchemaEnum of %s must have a value receiver", target)
	}
	actual, _ := encodings.LoadOrStore(target, encoding)
	return actual.(codecShape), nil
}

func (c encodingChain) model(target reflect.Type) (codecShape, error) {
	if target.Kind() == reflect.Interface && target.NumMethod() != 0 {
		return codecShape{}, fmt.Errorf("value: %s is an interface with methods; use a concrete type", target)
	}
	if opaqueType(target) {
		return codecShape{model: reflect.TypeFor[any]()}, nil
	}
	if _, standard := standardCodecs[target]; standard || target == reflect.TypeFor[jsonv1.Number]() {
		return codecShape{model: target}, nil
	}
	encoder, decoder := encoderFor(target), decoderFor(target)
	declared := reflect.PointerTo(target).Implements(reflect.TypeFor[schemaModeler]())
	if encoder == noCodec && decoder == noCodec && !declared {
		return codecShape{model: target}, nil
	}
	if encoder == textCodec && decoder == textCodec && !declared {
		return codecShape{model: reflect.TypeFor[string]()}, nil
	}
	if encoder == noCodec || decoder == noCodec || !target.Implements(reflect.TypeFor[schemaModeler]()) {
		return codecShape{}, fmt.Errorf("value: %s needs a marshaler, an unmarshaler and a JSONSchemaModel method with a value receiver", target)
	}
	model, err := encodingModel(target)
	if err != nil {
		return codecShape{}, err
	}
	encoding, err := c.resolve(model)
	if err != nil {
		return codecShape{}, err
	}
	if (encoder == textCodec || decoder == textCodec) && !stringModel(encoding.model) {
		return codecShape{}, fmt.Errorf("value: %s is encoded as text, so its JSONSchemaModel must return a string, not %s", target, encoding.model)
	}
	return encoding, nil
}

type standardCodec struct {
	kinds  string
	detail string
}

var standardCodecs = map[reflect.Type]standardCodec{
	reflect.TypeFor[time.Time]():         {kinds: `"`, detail: "must be an RFC 3339 timestamp"},
	reflect.TypeFor[jsonschema.Schema](): {kinds: "tf{", detail: "must be a JSON Schema"},
}

func stringModel(target reflect.Type) bool {
	return target.Kind() == reflect.String && target != reflect.TypeFor[jsonv1.Number]()
}

func enumMembers(target reflect.Type, model map[string]int) (map[string]int, error) {
	members := reflect.Zero(target).Interface().(stringEnumerator).JSONSchemaEnum()
	if len(members) == 0 {
		return nil, fmt.Errorf("value: the JSONSchemaEnum of %s returns no values", target)
	}
	index := make(map[string]int, len(members))
	for i, member := range members {
		if _, duplicate := index[member]; duplicate || !utf8.ValidString(member) {
			return nil, fmt.Errorf("value: the JSONSchemaEnum of %s must return different UTF-8 strings", target)
		}
		index[member] = i
	}
	if model != nil {
		next := 0
		for _, member := range members {
			if _, allowed := model[member]; !allowed {
				delete(index, member)
				continue
			}
			index[member] = next
			next++
		}
	}
	return index, nil
}

func encodingModel(target reflect.Type) (reflect.Type, error) {
	modelValue := reflect.Zero(target).Interface().(schemaModeler).JSONSchemaModel()
	if modelValue == nil {
		return nil, fmt.Errorf("value: the JSONSchemaModel of %s returns nil", target)
	}
	return reflect.TypeOf(modelValue), nil
}
