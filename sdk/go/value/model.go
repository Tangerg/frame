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

// Encoding is a detached projection of an admitted Go type. A nil Enum is
// unrestricted. An empty, non-nil Enum is a closed empty vocabulary.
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
	encoding := Encoding{Model: shape.model}
	if shape.enum != nil {
		encoding.Enum = make([]string, len(shape.enum))
		for name, index := range shape.enum {
			encoding.Enum[index] = name
		}
	}
	return encoding, nil
}

// Each member's ordinal preserves the authored order for generated code.
type codecShape struct {
	model reflect.Type
	enum  map[string]int
}

// A codec can appear as a root, a field, or another codec's model. The
// per-root shape graphs must all reference the same declaration.
var encodings sync.Map // reflect.Type -> codecShape

type encodingChain map[reflect.Type]bool

func (c encodingChain) resolve(target reflect.Type) (codecShape, error) {
	if target == nil {
		return codecShape{}, errors.New("value: value type is required")
	}
	if cached, ok := encodings.Load(target); ok {
		return cached.(codecShape), nil
	}
	if c[target] {
		return codecShape{}, fmt.Errorf("value: recursive encoding model for %s has no value shape", target)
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
			return codecShape{}, fmt.Errorf("value: string enum %s requires a string encoding model", target)
		}
		encoding.enum, err = enumMembers(target, encoding.enum)
		if err != nil {
			return codecShape{}, err
		}
	} else if reflect.PointerTo(target).Implements(reflect.TypeFor[stringEnumerator]()) {
		return codecShape{}, fmt.Errorf("value: %s requires a value-receiver JSONSchemaEnum", target)
	}
	actual, _ := encodings.LoadOrStore(target, encoding)
	return actual.(codecShape), nil
}

func (c encodingChain) model(target reflect.Type) (codecShape, error) {
	if target.Kind() == reflect.Interface && target.NumMethod() != 0 {
		return codecShape{}, fmt.Errorf("value: %s requires a concrete value type", target)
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
		return codecShape{}, fmt.Errorf("value: %s requires an encoder, decoder and value-receiver JSONSchemaModel", target)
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
		return codecShape{}, fmt.Errorf("value: text codec requires a string encoding model, got %s", encoding.model)
	}
	return encoding, nil
}

// standardCodec is a codec that cannot declare a JSONSchemaModel. The schema
// derivation publishes the JSON kinds it encodes; like an explicit codec, it
// still owns its finer refusals.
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
		return nil, fmt.Errorf("value: enum vocabulary for %s must not be empty", target)
	}
	index := make(map[string]int, len(members))
	for i, member := range members {
		if _, duplicate := index[member]; duplicate || !utf8.ValidString(member) {
			return nil, fmt.Errorf("value: enum vocabulary for %s requires distinct UTF-8 strings", target)
		}
		index[member] = i
	}
	// Narrow only after validating the complete declaration. A duplicate is
	// invalid even when the inner model would exclude it.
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
		return nil, fmt.Errorf("value: encoding model for %s must be a non-nil value", target)
	}
	return reflect.TypeOf(modelValue), nil
}
