package frame

import (
	"encoding/json/jsontext"
	"fmt"
	"slices"

	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

const ProtocolNamespace = "io.github.tangerg.frame/"

const CapabilityProtocol = ProtocolNamespace + "portable/1"

type MethodKind string

const (
	Query   MethodKind = "query"
	Command MethodKind = "command"
)

type MethodDescriptor struct {
	Name        string         `json:"name"`
	Kind        MethodKind     `json:"kind"`
	Target      string         `json:"target,omitzero"`
	Description string         `json:"description"`
	Input       jsontext.Value `json:"input"`
	Output      jsontext.Value `json:"output"`
	Stream      jsontext.Value `json:"stream,omitzero"`
}

func (d MethodDescriptor) clone() MethodDescriptor {
	d.Input = append(jsontext.Value(nil), d.Input...)
	d.Output = append(jsontext.Value(nil), d.Output...)
	d.Stream = append(jsontext.Value(nil), d.Stream...)
	return d
}

// Method describes one operation of a Capability with the JSON schemas of its
// input, its output and, if it streams, its chunks.
type Method struct {
	*methodContract
	description string
}

type methodContract struct {
	descriptor MethodDescriptor
	identity   framevalue.JSON
	input      framevalue.Schema
	output     framevalue.Schema
	stream     framevalue.Schema
}

func AdmitMethod(descriptor MethodDescriptor) (Method, error) {
	if err := descriptor.checkHeader(); err != nil {
		return Method{}, err
	}
	if err := descriptor.checkRawFields(); err != nil {
		return Method{}, err
	}
	if err := framevalue.CheckDescriptorValue(descriptor); err != nil {
		return Method{}, err
	}
	return descriptor.compile(make(methodSchemas))
}

type methodSchemas map[string]framevalue.Schema

func (s methodSchemas) admit(raw jsontext.Value) (framevalue.Schema, error) {
	if schema, ok := s[string(raw)]; ok {
		return schema, nil
	}
	schema, err := framevalue.AdmitSchema(raw)
	if err == nil {
		s[string(raw)] = schema
	}
	return schema, err
}

func (d MethodDescriptor) compile(schemas methodSchemas) (Method, error) {
	d = d.clone()
	input, err := schemas.admit(d.Input)
	if err != nil {
		return Method{}, fmt.Errorf("frame: input schema of method %s: %w", d.Name, err)
	}
	nullable, err := input.Matches([]byte(framevalue.Null))
	if err != nil {
		return Method{}, fmt.Errorf("frame: input schema of method %s: %w", d.Name, err)
	}
	if nullable {
		return Method{}, fmt.Errorf("frame: the input schema of method %s must not allow null", d.Name)
	}
	output, err := schemas.admit(d.Output)
	if err != nil {
		return Method{}, fmt.Errorf("frame: output schema of method %s: %w", d.Name, err)
	}
	var stream framevalue.Schema
	if len(d.Stream) != 0 {
		stream, err = schemas.admit(d.Stream)
		if err != nil {
			return Method{}, fmt.Errorf("frame: stream schema of method %s: %w", d.Name, err)
		}
	}
	description := d.Description
	d.Description = ""
	identity, err := framevalue.EncodeJSON(d)
	if err != nil {
		return Method{}, err
	}
	contract := &methodContract{descriptor: d, identity: identity, input: input, output: output, stream: stream}
	return Method{contract, description}, nil
}

func (m Method) Valid() bool { return m.methodContract != nil }

func (m Method) descriptorWithProse() MethodDescriptor {
	d := m.descriptor
	d.Description = m.description
	return d
}

func (d MethodDescriptor) checkHeader() error {
	if err := ValidateName("method name", d.Name); err != nil {
		return err
	}
	if d.Target != "" {
		if err := ValidateName("method target", d.Target); err != nil {
			return err
		}
	}
	if !slices.Contains(d.Kind.JSONSchemaEnum(), string(d.Kind)) {
		return fmt.Errorf("%w: method %s has the kind %.64q; use %s or %s", ErrInvalid, d.Name, d.Kind, Query, Command)
	}
	return nil
}

func (d MethodDescriptor) checkRawFields() error {
	if len(d.Description) > framevalue.PortableLimits().MaxDescriptorBytes {
		return framevalue.NewLimitError("the bytes of a description", framevalue.PortableLimits().MaxDescriptorBytes)
	}
	for _, raw := range []jsontext.Value{d.Input, d.Output, d.Stream} {
		if len(raw) != 0 {
			if err := framevalue.CheckDescriptor(raw); err != nil {
				return err
			}
		}
	}
	return nil
}

func (m Method) Name() string                 { return m.descriptor.Name }
func (m Method) Kind() MethodKind             { return m.descriptor.Kind }
func (m Method) Target() string               { return m.descriptor.Target }
func (m Method) Descriptor() MethodDescriptor { return m.descriptorWithProse().clone() }
func (m Method) Identity() framevalue.JSON    { return m.identity }

func (m Method) ValidateInput(input framevalue.JSON) error { return m.input.ValidateJSON(input) }

func (m Method) ValidateOutput(output framevalue.JSON) error { return m.output.ValidateJSON(output) }

func (m Method) Streaming() bool { return len(m.descriptor.Stream) != 0 }

func (m Method) ValidateChunk(chunk framevalue.JSON) error {
	if !m.Streaming() {
		return fmt.Errorf("frame: method %s does not stream", m.Name())
	}
	return m.stream.ValidateJSON(chunk)
}

type MethodConfig struct {
	Name        string
	Kind        MethodKind
	Target      string
	Description string
}

func NewMethod[Input, Output any](config MethodConfig) (Method, error) {
	return deriveMethod[Input, Output](config, nil)
}

func NewStreamingMethod[Input, Chunk, Output any](config MethodConfig) (Method, error) {
	chunk, err := framevalue.SchemaFor[Chunk]()
	if err != nil {
		return Method{}, fmt.Errorf("frame: chunk type of method %s: %w", config.Name, err)
	}
	return deriveMethod[Input, Output](config, chunk)
}

func deriveMethod[Input, Output any](config MethodConfig, chunk jsontext.Value) (Method, error) {
	input, err := framevalue.SchemaFor[Input]()
	if err != nil {
		return Method{}, fmt.Errorf("frame: input type of method %s: %w", config.Name, err)
	}
	output, err := framevalue.SchemaFor[Output]()
	if err != nil {
		return Method{}, fmt.Errorf("frame: output type of method %s: %w", config.Name, err)
	}
	return AdmitMethod(MethodDescriptor{Name: config.Name, Kind: config.Kind, Target: config.Target, Description: config.Description, Input: input, Output: output, Stream: chunk})
}

func (MethodKind) JSONSchemaEnum() []string { return []string{string(Query), string(Command)} }
