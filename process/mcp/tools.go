package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync/atomic"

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
	return p.bind(setup, metadata, maxFrameBytes)
}

func (p Tools) bind(setup framehost.Setup, metadata process.ExportMetadata, maxFrameBytes int) (boundSession, error) {
	if !setup.Valid() || maxFrameBytes <= 0 || p.MaxCatalogPages <= 0 {
		return nil, fmt.Errorf("%w: MCP tools requires a setup and positive limits", frame.ErrInvalid)
	}
	unit := setup.Unit()
	if len(unit.Imports) != 0 {
		return nil, fmt.Errorf("%w: standard MCP tools cannot implement Frame imports", frame.ErrContractMismatch)
	}
	c := &toolsConnection{maxFrameBytes: maxFrameBytes, pages: p.MaxCatalogPages, required: make(toolRequirements)}
	for _, export := range unit.Exports {
		contract, err := setup.Capability(export.Contract)
		if err != nil {
			return nil, err
		}
		service := &toolService{connection: c, members: make(map[string]*toolMember)}
		for _, descriptor := range contract.Descriptor().Methods {
			method, _ := contract.Method(descriptor.Name)
			result, err := p.resultOf(export, method.Name())
			if err != nil {
				return nil, err
			}
			member := &toolMember{method: method, result: result}
			if err := c.required.admit(export.Name, member); err != nil {
				return nil, err
			}
			service.members[method.Name()] = member
		}
		c.values = append(c.values, metadata.Export(export, service))
	}
	return c, nil
}

type toolsConnection struct {
	maxFrameBytes int
	pages         int
	required      toolRequirements
	values        []framehost.ExportValue
	session       *sdk.ClientSession
	discovering   atomic.Bool
}

func (c *toolsConnection) Connect(ctx context.Context, channel io.ReadWriteCloser) ([]framehost.ExportValue, error) {
	transport, err := NewTransport(channel, c.maxFrameBytes)
	if err != nil {
		return nil, err
	}
	return c.open(ctx, toolResultTransport{transport})
}

func (c *toolsConnection) open(ctx context.Context, transport sdk.Transport) ([]framehost.ExportValue, error) {
	session, err := connectSession(ctx, transport, func(client *sdk.Client) {
		client.AddSendingMiddleware(c.admitCatalogRequests)
	})
	if err != nil {
		return nil, err
	}
	c.session = session
	caps := session.InitializeResult().Capabilities
	if caps == nil || caps.Tools == nil {
		return nil, fmt.Errorf("%w: peer has no tools capability", frame.ErrContractMismatch)
	}
	if err := c.discover(ctx); err != nil {
		return nil, err
	}
	return c.values, nil
}

const listToolsMethod = "tools/list"

func (c *toolsConnection) admitCatalogRequests(next sdk.MethodHandler) sdk.MethodHandler {
	return func(ctx context.Context, method string, request sdk.Request) (sdk.Result, error) {
		// An SDK header refresh must not reopen the bounded discovery or replay
		// a command after its binding was admitted.
		if method == listToolsMethod && !c.discovering.Load() {
			return nil, fmt.Errorf("%w: MCP catalog discovery is closed", frame.ErrClosed)
		}
		return next(ctx, method, request)
	}
}

// Discovery can verify or refuse the frozen contract, never add a callable name.
func (c *toolsConnection) discover(ctx context.Context) error {
	c.discovering.Store(true)
	defer c.discovering.Store(false)
	found := make(map[string]bool, len(c.required))
	cursor := ""
	for range c.pages {
		page, err := c.session.ListTools(ctx, &sdk.ListToolsParams{Cursor: cursor})
		if err != nil {
			return errors.Join(err, frame.ContextError(ctx))
		}
		if err := c.required.bindPage(page.Tools, found); err != nil {
			return err
		}
		if page.NextCursor == "" {
			return c.required.requireAll(found)
		}
		if page.NextCursor == cursor {
			return fmt.Errorf("%w: repeated MCP tools cursor", frame.ErrContractMismatch)
		}
		cursor = page.NextCursor
	}
	return fmt.Errorf("%w: MCP tools catalog exceeds %d pages", frame.ErrCapacity, c.pages)
}

func (c *toolsConnection) Close(context.Context) error {
	if c.session != nil {
		return c.session.Close()
	}
	return nil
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
	connection *toolsConnection
	members    map[string]*toolMember
}

const commandIDMetadataKey = frame.ProtocolNamespace + "commandID"

// ToolError is an MCP tool's explicit failure. Result includes its content and metadata.
type ToolError struct{ Result value.JSON }

func (*ToolError) Error() string { return "mcp tool reported an error" }

func (s *toolService) Invoke(ctx context.Context, invocation frame.Invocation) (value.JSON, error) {
	if value.IsNil(ctx) {
		return value.JSON{}, frame.ErrInvalid
	}
	name := invocation.Member()
	member := s.members[name]
	if member == nil {
		return value.JSON{}, fmt.Errorf("%w: undeclared MCP member %q", frame.ErrContractMismatch, name)
	}
	if err := member.method.ValidateInvocation(invocation); err != nil {
		return value.JSON{}, errors.Join(frame.ErrContractMismatch, err)
	}
	raw := invocation.Input().Bytes()
	if len(raw) == 0 || raw[0] != '{' {
		return value.JSON{}, fmt.Errorf("%w: MCP tool arguments must be an object", frame.ErrContractMismatch)
	}
	if err := frame.ContextError(ctx); err != nil {
		return value.JSON{}, err
	}
	params := &sdk.CallToolParams{Name: name, Arguments: json.RawMessage(raw)}
	if invocation.Kind() == frame.Command {
		if err := params.Meta.Set(commandIDMetadataKey, invocation.CommandID()); err != nil {
			return value.JSON{}, err
		}
	}
	projection := new(toolResultProjection)
	defer projection.release()
	result, err := s.connection.session.CallTool(context.WithValue(ctx, toolResultProjectionKey{}, projection), params)
	if err != nil {
		return value.JSON{}, errors.Join(frame.ErrOutcomeUnknown, err, frame.ContextError(ctx))
	}
	if result.NeedsInput() {
		return value.JSON{}, fmt.Errorf("%w: MCP tool requested an unsupported input round", frame.ErrOutcomeUnknown)
	}
	reply, err := projection.admit()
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
