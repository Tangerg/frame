package mcp

import (
	"context"
	"fmt"
	"net/url"

	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
	sdk "github.com/Tangerg/go-sdk/mcp"
)

// TextResources maps each query to the text resource whose URI is its target.
func TextResources() Protocol {
	return queryProtocol("text-resources", func(caps *sdk.ServerCapabilities) bool { return caps.Resources != nil }, approveTextResource)
}

func approveTextResource(method frame.Method) (operation, error) {
	target := method.Target()
	uri, err := url.Parse(target)
	if err != nil || !uri.IsAbs() {
		return nil, fmt.Errorf("%w: the Target of query %s must be the absolute URI of a resource", frame.ErrContractMismatch, method.Name())
	}
	expected, err := frame.NewMethod[struct{}, string](frame.MethodConfig{Name: method.Name(), Kind: frame.Query, Target: target})
	if err != nil {
		return nil, err
	}
	if expected.Identity() != method.Identity() {
		return nil, fmt.Errorf("%w: query %s reads a text resource, so its input must be struct{} and its output string", frame.ErrContractMismatch, method.Name())
	}
	return textResource(target).read, nil
}

type textResource string

func (uri textResource) read(ctx context.Context, session *sdk.ClientSession, _ frame.Invocation) (framevalue.JSON, error) {
	reply, err := session.ReadResource(ctx, &sdk.ReadResourceParams{URI: string(uri)})
	if err != nil {
		return framevalue.JSON{}, callError(ctx, err)
	}
	if reply.NeedsInput() || len(reply.Contents) != 1 || reply.Contents[0].URI != string(uri) || reply.Contents[0].Blob != nil {
		return framevalue.JSON{}, fmt.Errorf("%w: the MCP server did not answer with one text for %s", frame.ErrOutcomeUnknown, string(uri))
	}
	result, err := framevalue.EncodeJSON(reply.Contents[0].Text)
	if err != nil {
		return framevalue.JSON{}, fmt.Errorf("%w: %w", frame.ErrOutcomeUnknown, err)
	}
	return result, nil
}
