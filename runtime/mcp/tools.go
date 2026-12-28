package mcp

import (
	"context"
	"fmt"

	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/runtime/transport"
	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
	sdk "github.com/Tangerg/go-sdk/mcp"
)

// ToolResult selects what a member returns from its tool call.
type ToolResult uint8

const (
	// StructuredResult returns structuredContent and requires the tool to
	// advertise the member's exact output schema.
	StructuredResult ToolResult = iota
	// EnvelopeResult returns the whole MCP result, including its content. The
	// member's output schema describes that result.
	EnvelopeResult
)

func (r ToolResult) valid() bool { return r == StructuredResult || r == EnvelopeResult }

// ToolConfig configures Tools. MaxCatalogPages limits how many pages of the
// tool list are read and must be positive.
type ToolConfig struct {
	MaxCatalogPages int
	// Result is called during setup for each member. If it is nil, every member
	// uses StructuredResult.
	Result func(frame.ExportDeclaration, string) ToolResult
}

func (p ToolConfig) resultOf(export frame.ExportDeclaration, member string) (ToolResult, error) {
	if p.Result == nil {
		return StructuredResult, nil
	}
	result := p.Result(export, member)
	if !result.valid() {
		return 0, fmt.Errorf("%w: ToolConfig.Result returned an unknown ToolResult for method %s of export %s", frame.ErrInvalid, member, export.Name)
	}
	return result, nil
}

// Tools matches each declared unary member to an MCP tool of the same name.
func Tools(config ToolConfig) Protocol {
	return Protocol{name: "tools", bind: config.bind}
}

func (p ToolConfig) bind(setup framehost.Setup, metadata transport.ExportMetadata, maximum int) (*sessionBinding, error) {
	if p.MaxCatalogPages <= 0 {
		return nil, fmt.Errorf("%w: ToolConfig needs a positive MaxCatalogPages", frame.ErrInvalid)
	}
	catalog := toolCatalog{pages: p.MaxCatalogPages, required: make(toolRequirements)}
	return bindSession(setup, metadata, maximum, catalog.admit, func(export frame.ExportDeclaration, method frame.Method) (operation, error) {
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

const commandIDMetadataKey = frame.ProtocolNamespace + "commandID"

// ToolError reports that the tool itself failed. Result is the whole MCP
// result.
type ToolError struct{ Result framevalue.JSON }

func (*ToolError) Error() string {
	return "mcp: the tool reported an error; see the Result of the ToolError"
}

func (form ToolResult) call(ctx context.Context, session *sdk.ClientSession, invocation frame.Invocation) (framevalue.JSON, error) {
	name := invocation.Member()
	params := &sdk.CallToolParams{Name: name, Arguments: invocation.Input().Bytes()}
	if invocation.Kind() == frame.Command {
		if err := params.Meta.Set(commandIDMetadataKey, invocation.CommandID()); err != nil {
			return framevalue.JSON{}, err
		}
	}
	result, err := session.CallTool(ctx, params)
	if err != nil {
		return framevalue.JSON{}, callError(ctx, err)
	}
	if result.NeedsInput() {
		return framevalue.JSON{}, fmt.Errorf("%w: the tool %s asked for more input", frame.ErrOutcomeUnknown, name)
	}
	reply, err := framevalue.ParseJSON(result.Raw())
	if err != nil {
		return framevalue.JSON{}, fmt.Errorf("%w: %w", frame.ErrOutcomeUnknown, err)
	}
	if result.IsError {
		return framevalue.JSON{}, &ToolError{Result: reply}
	}
	if form == EnvelopeResult {
		return reply, nil
	}
	if result.StructuredContent == nil {
		return framevalue.JSON{}, fmt.Errorf("%w: the tool %s returned no structuredContent", frame.ErrOutcomeUnknown, name)
	}
	reply, err = framevalue.EncodeJSON(result.StructuredContent)
	if err != nil {
		return framevalue.JSON{}, fmt.Errorf("%w: %w", frame.ErrOutcomeUnknown, err)
	}
	return reply, nil
}
