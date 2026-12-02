package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/Tangerg/frame"
	framehost "github.com/Tangerg/frame/host"
	"github.com/Tangerg/frame/process"
	"github.com/Tangerg/frame/value"
	sdk "github.com/Tangerg/go-sdk/mcp"
)

const ToolsProfile framehost.Profile = "mcp-tools"

// ToolResult is what a member returns from its tool call.
type ToolResult uint8

const (
	// StructuredResult returns structuredContent and requires the tool to
	// advertise the member's exact output schema.
	StructuredResult ToolResult = iota
	// EnvelopeResult returns the entire MCP result envelope, including
	// unstructured content; the member's output declares that envelope.
	EnvelopeResult
)

func (r ToolResult) valid() bool { return r == StructuredResult || r == EnvelopeResult }

// Tools matches each declared unary member to an MCP tool of the same name.
// MaxCatalogPages must be positive and bounds discovery, including empty pages.
type Tools struct {
	MaxCatalogPages int
	// Result chooses each member's result; nil chooses StructuredResult for
	// every member. The choice is frozen at setup.
	Result func(framehost.ExportDeclaration, string) ToolResult
}

func (p Tools) resultOf(export framehost.ExportDeclaration, member string) (ToolResult, error) {
	if p.Result == nil {
		return StructuredResult, nil
	}
	result := p.Result(export, member)
	if !result.valid() {
		return 0, fmt.Errorf("%w: MCP tool result for %s.%s", frame.ErrInvalid, export.Name, member)
	}
	return result, nil
}

func (Tools) Profile() framehost.Profile { return ToolsProfile }

func (Tools) httpProfile() framehost.Profile { return HTTPToolsProfile }

func (p Tools) Prepare(setup framehost.Setup, metadata process.ExportMetadata, maxFrameBytes int) (process.Connection, error) {
	session, err := p.bind(setup, metadata, maxFrameBytes)
	if err != nil {
		return nil, err
	}
	return session, nil
}

func (p Tools) bind(setup framehost.Setup, metadata process.ExportMetadata, maxFrameBytes int) (*sessionBinding, error) {
	if p.MaxCatalogPages <= 0 {
		return nil, fmt.Errorf("%w: MCP tools requires a positive catalog page limit", frame.ErrInvalid)
	}
	unit := setup.Unit()
	if len(unit.Imports) != 0 {
		return nil, fmt.Errorf("%w: standard MCP tools cannot implement Frame imports", frame.ErrContractMismatch)
	}
	catalog := toolCatalog{pages: p.MaxCatalogPages, required: make(toolRequirements)}
	c := &sessionBinding{
		lifetime: setup.Lifetime(), maximum: maxFrameBytes, admit: catalog.admit,
	}
	for _, export := range unit.Exports {
		contract, err := setup.Capability(export.Contract)
		if err != nil {
			return nil, err
		}
		service := &toolService{connection: c, members: make(map[string]*toolMember)}
		for _, method := range contract.Methods() {
			result, err := p.resultOf(export, method.Name())
			if err != nil {
				return nil, err
			}
			member := &toolMember{method: method, result: result}
			if err := catalog.required.admit(export.Name, member); err != nil {
				return nil, err
			}
			service.members[method.Name()] = member
		}
		c.values = append(c.values, metadata.Export(export, service))
	}
	return c, nil
}

type toolMember struct {
	method *frame.Method
	result ToolResult
}

// Preserve the SDK's json.Number and its content-specific wire marshaling.
func sdkValue(v any) (value.JSON, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return value.JSON{}, err
	}
	return value.ParseJSON(data)
}

type toolService struct {
	connection *sessionBinding
	members    map[string]*toolMember
}

const commandIDMetadataKey = frame.ProtocolNamespace + "commandID"

// ToolError is an MCP tool's explicit failure. Result includes its content and metadata.
type ToolError struct{ Result value.JSON }

func (*ToolError) Error() string { return "mcp tool reported an error" }

func (s *toolService) Invoke(ctx context.Context, invocation frame.Invocation) (value.JSON, error) {
	name := invocation.Member()
	member := s.members[name]
	if member == nil {
		return value.JSON{}, fmt.Errorf("%w: undeclared MCP member %q", frame.ErrContractMismatch, name)
	}
	if err := member.method.ValidateInvocation(invocation); err != nil {
		return value.JSON{}, errors.Join(frame.ErrContractMismatch, err)
	}
	if err := frame.ContextError(ctx); err != nil {
		return value.JSON{}, err
	}
	params := &sdk.CallToolParams{Name: name, Arguments: json.RawMessage(invocation.Input().Bytes())}
	if invocation.Kind() == frame.Command {
		if err := params.Meta.Set(commandIDMetadataKey, invocation.CommandID()); err != nil {
			return value.JSON{}, err
		}
	}
	result, err := s.connection.session.CallTool(ctx, params)
	if err != nil {
		return value.JSON{}, errors.Join(frame.ErrOutcomeUnknown, err, frame.ContextError(ctx))
	}
	if result.NeedsInput() {
		return value.JSON{}, fmt.Errorf("%w: MCP tool requested an unsupported input round", frame.ErrOutcomeUnknown)
	}
	reply, err := admitToolResult(result.Raw())
	if err != nil {
		return value.JSON{}, errors.Join(frame.ErrOutcomeUnknown, err)
	}
	if result.IsError {
		return value.JSON{}, &ToolError{Result: reply}
	}
	if member.result == StructuredResult {
		if result.StructuredContent == nil {
			return value.JSON{}, fmt.Errorf("%w: MCP tool %q omitted structuredContent", frame.ErrOutcomeUnknown, name)
		}
		reply, err = sdkValue(result.StructuredContent)
	}
	if err == nil {
		err = member.method.ValidateOutput(reply.Bytes())
	}
	if err != nil {
		return value.JSON{}, errors.Join(frame.ErrOutcomeUnknown, err)
	}
	return reply, nil
}
