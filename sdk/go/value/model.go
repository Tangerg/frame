package value

import (
	jsonv1 "encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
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
	shapes, err := admitTypes(target)
	if err != nil {
		return Encoding{}, err
	}
	encoding := shapes[target].Encoding
	encoding.Enum = slices.Clone(encoding.Enum)
	return encoding, nil
}

// A codec can appear as a root, a field, or another codec's model. The
// per-root shape graphs must all reference the same declaration.
var encodings sync.Map // reflect.Type -> Encoding

type encodingChain map[reflect.Type]bool

func (c encodingChain) resolve(target reflect.Type) (Encoding, error) {
	if target == nil {
		return Encoding{}, errors.New("value: value type is required")
	}
	if cached, ok := encodings.Load(target); ok {
		return cached.(Encoding), nil
	}
	if c[target] {
		return Encoding{}, fmt.Errorf("value: recursive encoding model for %s has no value shape", target)
	}
	c[target] = true
	if target.Kind() == reflect.Pointer {
		return c.resolve(target.Elem())
	}
	encoding, err := c.model(target)
	if err != nil {
		return Encoding{}, err
	}
	if target.Implements(reflect.TypeFor[stringEnumerator]()) {
		if !stringModel(encoding.Model) {
			return Encoding{}, fmt.Errorf("value: string enum %s requires a string encoding model", target)
		}
		members, err := enumMembers(target)
		if err != nil {
			return Encoding{}, err
		}
		// A codec may narrow its model's vocabulary. Never edit either
		// the author's slice or the already admitted inner vocabulary.
		members = slices.Clone(members)
		if encoding.Enum != nil {
			members = slices.DeleteFunc(members, func(member string) bool {
				return !slices.Contains(encoding.Enum, member)
			})
		}
		encoding.Enum = members
	} else if reflect.PointerTo(target).Implements(reflect.TypeFor[stringEnumerator]()) {
		return Encoding{}, fmt.Errorf("value: %s requires a value-receiver JSONSchemaEnum", target)
	}
	actual, _ := encodings.LoadOrStore(target, encoding)
	return actual.(Encoding), nil
}

func (c encodingChain) model(target reflect.Type) (Encoding, error) {
	if target.Kind() == reflect.Interface && target.NumMethod() != 0 {
		return Encoding{}, fmt.Errorf("value: %s requires a concrete value type", target)
	}
	if opaqueType(target) {
		return Encoding{Model: reflect.TypeFor[any]()}, nil
	}
	if _, standard := standardCodecs[target]; standard || target == reflect.TypeFor[jsonv1.Number]() {
		return Encoding{Model: target}, nil
	}
	encoder, decoder := encoderFor(target), decoderFor(target)
	declared := reflect.PointerTo(target).Implements(reflect.TypeFor[schemaModeler]())
	if encoder == noCodec && decoder == noCodec && !declared {
		return Encoding{Model: target}, nil
	}
	if encoder == textCodec && decoder == textCodec && !declared {
		return Encoding{Model: reflect.TypeFor[string]()}, nil
	}
	if encoder == noCodec || decoder == noCodec || !target.Implements(reflect.TypeFor[schemaModeler]()) {
		return Encoding{}, fmt.Errorf("value: %s requires an encoder, decoder and value-receiver JSONSchemaModel", target)
	}
	model, err := encodingModel(target)
	if err != nil {
		return Encoding{}, err
	}
	encoding, err := c.resolve(model)
	if err != nil {
		return Encoding{}, err
	}
	if (encoder == textCodec || decoder == textCodec) && !stringModel(encoding.Model) {
		return Encoding{}, fmt.Errorf("value: text codec requires a string encoding model, got %s", encoding.Model)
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

func enumMembers(target reflect.Type) ([]string, error) {
	members := reflect.Zero(target).Interface().(stringEnumerator).JSONSchemaEnum()
	if len(members) == 0 {
		return nil, fmt.Errorf("value: enum vocabulary for %s must not be empty", target)
	}
	for index, member := range members {
		if !utf8.ValidString(member) || slices.Contains(members[:index], member) {
			return nil, fmt.Errorf("value: enum vocabulary for %s requires distinct UTF-8 strings", target)
		}
	}
	return members, nil
}

func encodingModel(target reflect.Type) (reflect.Type, error) {
	modelValue := reflect.Zero(target).Interface().(schemaModeler).JSONSchemaModel()
	if modelValue == nil {
		return nil, fmt.Errorf("value: encoding model for %s must be a non-nil value", target)
	}
	return reflect.TypeOf(modelValue), nil
}
