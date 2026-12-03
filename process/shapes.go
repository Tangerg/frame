package process

import (
	"encoding/json/jsontext"
	"reflect"
	"sync"

	framehost "github.com/Tangerg/frame/host"
	framevalue "github.com/Tangerg/frame/value"
)

// The stdio message variants. Each is identified by exactly the members it
// carries; Go, Node and Python admit messages against these shapes.
type (
	requestMessage struct {
		ID     string         `json:"id"`
		Method string         `json:"method"`
		Params jsontext.Value `json:"params"`
	}
	cancelMessage struct {
		Method string         `json:"method"`
		Params jsontext.Value `json:"params"`
	}
	resultMessage struct {
		ID     string         `json:"id"`
		Result jsontext.Value `json:"result"`
	}
	failureMessage struct {
		ID    string  `json:"id"`
		Error Problem `json:"error"`
	}
)

// rawEnvelope keeps every member as sent: a nil member was absent, while an
// explicit null is present.
type rawEnvelope struct {
	ID     jsontext.Value `json:"id"`
	Method jsontext.Value `json:"method"`
	Params jsontext.Value `json:"params"`
	Result jsontext.Value `json:"result"`
	Error  jsontext.Value `json:"error"`
}

func (r rawEnvelope) present() []string {
	var names []string
	value := reflect.ValueOf(r)
	for _, field := range framevalue.Fields(reflect.TypeFor[rawEnvelope]()) {
		if !value.FieldByName(field.GoName).IsNil() {
			names = append(names, field.Name)
		}
	}
	return names
}

// wireMessages associates each portable message name with its actual codec.
type wireMessages struct {
	Request     requestMessage        `json:"request"`
	Cancel      cancelMessage         `json:"cancel"`
	Result      resultMessage         `json:"result"`
	Failure     failureMessage        `json:"failure"`
	Problem     Problem               `json:"problem"`
	Hello       hello                 `json:"hello"`
	Description description           `json:"description"`
	Preparation preparation           `json:"preparation"`
	Grant       offered               `json:"grant"`
	Source      framehost.ExportRef   `json:"source"`
	Contract    framehost.ContractRef `json:"contract"`
	Call        callParams            `json:"call"`
	Chunk       chunkParams           `json:"chunk"`
	Cancelled   cancelParams          `json:"cancelled"`
}

// WireProfile identifies the complete message schemas and the compact member
// sets used by portable decoders. Protocol hashes every other published member.
type WireProfile struct {
	Protocol      framevalue.Digest           `json:"protocol,omitzero"`
	MessageSchema framevalue.Digest           `json:"messageSchema"`
	Shapes        map[string]framevalue.Shape `json:"shapes"`
	Wire          WireSpecification           `json:"wire"`
}

var currentWire = sync.OnceValue(wireProfileFor[wireMessages])

func wireProfileFor[Messages any]() WireProfile {
	schema, err := framevalue.SchemaFor[Messages]()
	if err != nil {
		panic(err)
	}
	document, err := framevalue.ParseJSON(schema)
	if err != nil {
		panic(err)
	}
	profile := WireProfile{MessageSchema: document.Digest(), Shapes: wireShapes[Messages](), Wire: wire}
	identity, err := framevalue.EncodeJSON(profile)
	if err != nil {
		panic(err)
	}
	profile.Protocol = identity.Digest()
	return profile
}

// CurrentWireProfile returns a fresh projection; changing it cannot change admission.
func CurrentWireProfile() WireProfile {
	profile := currentWire()
	profile.Shapes = wireShapes[wireMessages]()
	return profile
}

func wireShapes[Messages any]() map[string]framevalue.Shape {
	fields := framevalue.Fields(reflect.TypeFor[Messages]())
	shapes := make(map[string]framevalue.Shape, len(fields))
	for _, field := range fields {
		shapes[field.Name] = framevalue.ShapeOf(field.Type)
	}
	return shapes
}
