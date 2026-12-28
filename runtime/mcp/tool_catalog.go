package mcp

import (
	"context"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
	sdk "github.com/Tangerg/go-sdk/mcp"
)

type toolCatalog struct {
	pages    int
	required toolRequirements
}

func (c toolCatalog) admit(ctx context.Context, client *sdk.Client, session *sdk.ClientSession) error {
	if err := requireCapability(session, "tools", func(capabilities *sdk.ServerCapabilities) bool { return capabilities.Tools != nil }); err != nil {
		return err
	}
	if err := c.discover(ctx, session); err != nil {
		return err
	}
	client.AddSendingMiddleware(refuseCatalogRefresh)
	return nil
}

const listToolsMethod = "tools/list"

func refuseCatalogRefresh(next sdk.MethodHandler) sdk.MethodHandler {
	return func(ctx context.Context, method string, request sdk.Request) (sdk.Result, error) {
		if method == listToolsMethod {
			return nil, fmt.Errorf("%w: the tool list is read only once", frame.ErrClosed)
		}
		return next(ctx, method, request)
	}
}

func (c toolCatalog) discover(ctx context.Context, session *sdk.ClientSession) error {
	found := make(map[string]bool, len(c.required))
	cursor := ""
	for range c.pages {
		page, err := session.ListTools(ctx, &sdk.ListToolsParams{Cursor: cursor})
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
			return fmt.Errorf("%w: the tool list of the MCP server repeats a page", frame.ErrContractMismatch)
		}
		cursor = page.NextCursor
	}
	return fmt.Errorf("%w: the tool list of the MCP server has more pages than MaxCatalogPages, which is %d", frame.ErrCapacity, c.pages)
}

type toolSchema struct {
	value  framevalue.JSON
	export string
}

type toolRequirement struct {
	input    toolSchema
	output   *toolSchema
	readOnly bool
}

type toolRequirements map[string]toolRequirement

func (r toolRequirements) admit(export string, method frame.Method, result ToolResult) error {
	descriptor := method.Descriptor()
	if descriptor.Target != "" {
		return fmt.Errorf("%w: method %s must not have a Target, because it calls the tool of the same name", frame.ErrContractMismatch, descriptor.Name)
	}
	var schema struct {
		Type framevalue.SchemaType `json:"type"`
	}
	if err := json.Unmarshal(descriptor.Input, &schema); err != nil || schema.Type != framevalue.SchemaTypeObject {
		return fmt.Errorf("%w: the input of method %s must be an object, because it calls a tool", frame.ErrContractMismatch, descriptor.Name)
	}
	input, err := framevalue.ParseJSON(descriptor.Input)
	if err != nil {
		return err
	}
	required := toolRequirement{input: toolSchema{value: input, export: export}, readOnly: descriptor.Kind == frame.Query}
	if result == StructuredResult {
		output, err := framevalue.ParseJSON(descriptor.Output)
		if err != nil {
			return err
		}
		required.output = &toolSchema{value: output, export: export}
	}
	if prior, exists := r[descriptor.Name]; exists {
		if prior.input.value != required.input.value {
			return fmt.Errorf("%w: exports %s and %s disagree on the input of tool %s", frame.ErrContractMismatch, prior.input.export, export, descriptor.Name)
		}
		if prior.output != nil && required.output != nil && prior.output.value != required.output.value {
			return fmt.Errorf("%w: exports %s and %s disagree on the output of tool %s", frame.ErrContractMismatch, prior.output.export, export, descriptor.Name)
		}
		required.input = prior.input
		if prior.output != nil {
			required.output = prior.output
		}
		required.readOnly = prior.readOnly || required.readOnly
	}
	r[descriptor.Name] = required
	return nil
}

func (r toolRequirements) bindPage(tools []*sdk.Tool, found map[string]bool) error {
	for _, tool := range tools {
		required, declared := r[tool.Name]
		if !declared {
			continue
		}
		if err := required.bind(tool); err != nil {
			return err
		}
		found[tool.Name] = true
	}
	return nil
}

func (r toolRequirements) requireAll(found map[string]bool) error {
	for _, name := range slices.Sorted(maps.Keys(r)) {
		if !found[name] {
			return fmt.Errorf("%w: the MCP server has no tool %s", frame.ErrContractMismatch, name)
		}
	}
	return nil
}

func (r toolRequirement) bind(tool *sdk.Tool) error {
	if r.readOnly && (tool.Annotations == nil || !tool.Annotations.ReadOnlyHint) {
		return fmt.Errorf("%w: the tool %s has no readOnlyHint, but a query calls it", frame.ErrContractMismatch, tool.Name)
	}
	if !matchesSchema(r.input.value, tool.InputSchema) {
		return fmt.Errorf("%w: the inputSchema of tool %s is not the input schema of the method", frame.ErrContractMismatch, tool.Name)
	}
	if r.output != nil && !matchesSchema(r.output.value, tool.OutputSchema) {
		return fmt.Errorf("%w: the outputSchema of tool %s is not the output schema of the method", frame.ErrContractMismatch, tool.Name)
	}
	return nil
}

func matchesSchema(declared framevalue.JSON, advertised any) bool {
	actual, err := framevalue.EncodeJSON(advertised)
	return err == nil && declared == actual
}
