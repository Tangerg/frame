package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/Tangerg/frame/sdk/go"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	"github.com/Tangerg/frame/sdk/go/process"
	"github.com/Tangerg/frame/sdk/go/value"
	sdk "github.com/Tangerg/go-sdk/mcp"
)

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

// ToolConfig selects catalog admission and result projection.
// MaxCatalogPages must be positive and bounds discovery, including empty pages.
type ToolConfig struct {
	MaxCatalogPages int
	// Result chooses each member's result; nil chooses StructuredResult for
	// every member. The choice is frozen at setup.
	Result func(framehost.ExportDeclaration, string) ToolResult
}

func (p ToolConfig) resultOf(export framehost.ExportDeclaration, member string) (ToolResult, error) {
	if p.Result == nil {
		return StructuredResult, nil
	}
	result := p.Result(export, member)
	if !result.valid() {
		return 0, fmt.Errorf("%w: MCP tool result for %s.%s", frame.ErrInvalid, export.Name, member)
	}
	return result, nil
}

// Tools matches each declared unary member to an MCP tool of the same name.
func Tools(config ToolConfig) Protocol {
	return Protocol{name: "tools", bind: config.bind}
}

func (p ToolConfig) bind(setup framehost.Setup, metadata process.ExportMetadata, maximum int) (*sessionBinding, error) {
	if p.MaxCatalogPages <= 0 {
		return nil, fmt.Errorf("%w: MCP tools requires a positive catalog page limit", frame.ErrInvalid)
	}
	catalog := toolCatalog{pages: p.MaxCatalogPages, required: make(toolRequirements)}
	return bindSession(setup, metadata, maximum, catalog.admit, func(export framehost.ExportDeclaration, method frame.Method) (operation, error) {
		result, err := p.resultOf(export, method.Name())
		if err != nil {
			return nil, err
		}
		if err := catalog.required.admit(export.Name, method, result); err != nil {
			return nil, err
		}
		return result.call, nil
	})
}

// Preserve the SDK's json.Number and its content-specific wire marshaling.
func sdkValue(v any) (value.JSON, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return value.JSON{}, err
	}
	return value.ParseJSON(data)
}

const commandIDMetadataKey = frame.ProtocolNamespace + "commandID"

// ToolError is an MCP tool's explicit failure. Result includes its content and metadata.
type ToolError struct{ Result value.JSON }

func (*ToolError) Error() string { return "mcp tool reported an error" }

func (form ToolResult) call(ctx context.Context, session *sdk.ClientSession, invocation frame.Invocation) (value.JSON, error) {
	name := invocation.Member()
	params := &sdk.CallToolParams{Name: name, Arguments: invocation.Input().Bytes()}
	if invocation.Kind() == frame.Command {
		if err := params.Meta.Set(commandIDMetadataKey, invocation.CommandID()); err != nil {
			return value.JSON{}, err
		}
	}
	result, err := session.CallTool(ctx, params)
	if err != nil {
		return value.JSON{}, errors.Join(frame.ErrOutcomeUnknown, err, frame.ContextError(ctx))
	}
	if result.NeedsInput() {
		return value.JSON{}, fmt.Errorf("%w: MCP tool requested an unsupported input round", frame.ErrOutcomeUnknown)
	}
	reply, err := value.ParseJSON(result.Raw())
	if err != nil {
		return value.JSON{}, errors.Join(frame.ErrOutcomeUnknown, err)
	}
	if result.IsError {
		return value.JSON{}, &ToolError{Result: reply}
	}
	if form == EnvelopeResult {
		if result.Content == nil {
			return value.JSON{}, fmt.Errorf("%w: MCP tool %q omitted the content array", frame.ErrOutcomeUnknown, name)
		}
		return reply, nil
	}
	if result.StructuredContent == nil {
		return value.JSON{}, fmt.Errorf("%w: MCP tool %q omitted structuredContent", frame.ErrOutcomeUnknown, name)
	}
	reply, err = sdkValue(result.StructuredContent)
	if err != nil {
		return value.JSON{}, errors.Join(frame.ErrOutcomeUnknown, err)
	}
	return reply, nil
}
