package frame

import (
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"slices"

	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

// ProtocolNamespace prefixes every wire identifier Frame publishes, so its
// protocols cannot collide with an application's or a plugin's names.
const ProtocolNamespace = "io.github.tangerg.frame/"

// CapabilityProtocol identifies public wire behavior, independently of private releases.
// Only the current contract is admitted; a source relocation does not change it.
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

// A Method shares immutable validators and identity across every binding.
// Publisher prose can be omitted without rebuilding the contract.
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

// One bounded admission shares only byte-identical rules. The methods retain
// the validators, not the lookup table or the publisher's mutable buffers.
type methodSchemas map[string]framevalue.Schema

func (schemas methodSchemas) admit(raw jsontext.Value) (framevalue.Schema, error) {
	if schema, ok := schemas[string(raw)]; ok {
		return schema, nil
	}
	schema, err := framevalue.AdmitSchema(raw)
	if err == nil {
		schemas[string(raw)] = schema
	}
	return schema, err
}

// Admission checks the enclosing method or capability budget before compiling its schemas.
func (descriptor MethodDescriptor) compile(schemas methodSchemas) (Method, error) {
	descriptor = descriptor.clone()
	input, err := schemas.admit(descriptor.Input)
	if err != nil {
		return Method{}, fmt.Errorf("frame: %s input contract: %w", descriptor.Name, err)
	}
	nullable, err := input.Matches([]byte(framevalue.Null))
	if err != nil {
		return Method{}, fmt.Errorf("frame: %s input null check: %w", descriptor.Name, err)
	}
	if nullable {
		return Method{}, errors.New("frame: method input must exclude null")
	}
	output, err := schemas.admit(descriptor.Output)
	if err != nil {
		return Method{}, fmt.Errorf("frame: %s output contract: %w", descriptor.Name, err)
	}
	var stream framevalue.Schema
	if len(descriptor.Stream) != 0 {
		stream, err = schemas.admit(descriptor.Stream)
		if err != nil {
			return Method{}, fmt.Errorf("frame: %s stream contract: %w", descriptor.Name, err)
		}
	}
	description := descriptor.Description
	descriptor.Description = ""
	identity, err := framevalue.EncodeJSON(descriptor)
	if err != nil {
		return Method{}, err
	}
	contract := &methodContract{descriptor: descriptor, identity: identity, input: input, output: output, stream: stream}
	return Method{contract, description}, nil
}

func (m Method) Valid() bool { return m.methodContract != nil }

func (m Method) descriptorWithProse() MethodDescriptor {
	d := m.descriptor
	d.Description = m.description
	return d
}

func (descriptor MethodDescriptor) checkHeader() error {
	if !ValidName(descriptor.Name) || (descriptor.Target != "" && !ValidName(descriptor.Target)) {
		return errors.New("frame: method name and declared target must be bounded tokens")
	}
	if !slices.Contains(descriptor.Kind.JSONSchemaEnum(), string(descriptor.Kind)) {
		return errors.New("frame: method kind must be query or command")
	}
	return nil
}

func (descriptor MethodDescriptor) checkRawFields() error {
	if len(descriptor.Description) > framevalue.PortableLimits().MaxDescriptorBytes {
		return framevalue.NewLimitError("method description bytes", framevalue.PortableLimits().MaxDescriptorBytes)
	}
	for _, raw := range []jsontext.Value{descriptor.Input, descriptor.Output, descriptor.Stream} {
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

func (m Method) ValidateInput(input framevalue.JSON) error {
	if err := input.Validate(); err != nil {
		return err
	}
	return m.input.Validate(input.Bytes())
}

func (m Method) ValidateOutput(output jsontext.Value) error {
	return m.output.Validate(output)
}

// Streaming reports whether the contract declares a chunk schema; callers pair
// it with the presence of an emit callback before dispatch.
func (m Method) Streaming() bool { return len(m.descriptor.Stream) != 0 }

func (m Method) ValidateChunk(chunk jsontext.Value) error {
	if !m.Streaming() {
		return errors.New("frame: method does not support streaming")
	}
	return m.stream.Validate(chunk)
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
		return Method{}, fmt.Errorf("frame: %s stream codec: %w", config.Name, err)
	}
	return deriveMethod[Input, Output](config, chunk)
}

func deriveMethod[Input, Output any](config MethodConfig, chunk jsontext.Value) (Method, error) {
	input, err := framevalue.SchemaFor[Input]()
	if err != nil {
		return Method{}, fmt.Errorf("frame: %s input codec: %w", config.Name, err)
	}
	output, err := framevalue.SchemaFor[Output]()
	if err != nil {
		return Method{}, fmt.Errorf("frame: %s output codec: %w", config.Name, err)
	}
	return AdmitMethod(MethodDescriptor{Name: config.Name, Kind: config.Kind, Target: config.Target, Description: config.Description, Input: input, Output: output, Stream: chunk})
}

func (MethodKind) JSONSchemaEnum() []string { return []string{string(Query), string(Command)} }
