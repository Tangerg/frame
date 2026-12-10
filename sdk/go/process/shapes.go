package process

import (
	"encoding/json/jsontext"
	"reflect"
	"sync"

	"github.com/Tangerg/frame/sdk/go"
	framecall "github.com/Tangerg/frame/sdk/go/call"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
	"github.com/samber/lo"
)

// The stdio message variants. Each is identified by exactly the members it
// carries; Go and Node admit messages against these shapes.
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
	refusalMessage struct {
		ID      string        `json:"id"`
		Refusal frame.Refusal `json:"refusal"`
	}
)

// wireMessages associates each portable message name with its actual codec.
type wireMessages struct {
	Request     requestMessage        `json:"request"`
	Cancel      cancelMessage         `json:"cancel"`
	Result      resultMessage         `json:"result"`
	Failure     failureMessage        `json:"failure"`
	Refused     refusalMessage        `json:"refused"`
	Problem     Problem               `json:"problem"`
	Refusal     frame.Refusal         `json:"refusal"`
	Hello       hello                 `json:"hello"`
	Description description           `json:"description"`
	Preparation preparation           `json:"preparation"`
	Grant       offered               `json:"grant"`
	Source      framehost.ExportRef   `json:"source"`
	Contract    framehost.ContractRef `json:"contract"`
	Call        callParams            `json:"call"`
	Invocation  framecall.Invocation  `json:"invocation"`
	Target      framecall.Target      `json:"target"`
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
	return lo.SliceToMap(framevalue.Fields(reflect.TypeFor[Messages]()), func(field framevalue.Field) (string, framevalue.Shape) {
		return field.Name, framevalue.ShapeOf(field.Type)
	})
}
