package mcp

import (
	"context"
	"errors"
	"fmt"
	"net/url"

	"github.com/Tangerg/frame/sdk/go"
	"github.com/Tangerg/frame/sdk/go/value"
	sdk "github.com/Tangerg/go-sdk/mcp"
)

// TextResources maps a unary query to the resource URI in its approved contract.
func TextResources() Protocol {
	return queryProtocol("text-resources", func(caps *sdk.ServerCapabilities) bool { return caps.Resources != nil }, approveTextResource)
}

func approveTextResource(method *frame.Method) (operation, error) {
	target := method.Target()
	uri, err := url.Parse(target)
	if err != nil || !uri.IsAbs() {
		return nil, fmt.Errorf("%w: mcp resource %q requires an absolute target URI", frame.ErrContractMismatch, method.Name())
	}
	expected, err := frame.NewMethod[struct{}, string](frame.MethodConfig{Name: method.Name(), Kind: frame.Query, Target: target})
	if err != nil {
		return nil, err
	}
	if expected.Identity() != method.Identity() {
		return nil, fmt.Errorf("%w: mcp resource %q requires an empty-object query returning text", frame.ErrContractMismatch, method.Name())
	}
	return textResource(target).read, nil
}

type textResource string

func (uri textResource) read(ctx context.Context, session *sdk.ClientSession, _ frame.Invocation) (value.JSON, error) {
	reply, err := session.ReadResource(ctx, &sdk.ReadResourceParams{URI: string(uri)})
	if err != nil {
		return value.JSON{}, errors.Join(frame.ErrOutcomeUnknown, err, frame.ContextError(ctx))
	}
	if reply.NeedsInput() || len(reply.Contents) != 1 || reply.Contents[0] == nil {
		return value.JSON{}, fmt.Errorf("%w: mcp read requires one text result", frame.ErrOutcomeUnknown)
	}
	content := reply.Contents[0]
	if content.URI != string(uri) || content.Blob != nil {
		return value.JSON{}, fmt.Errorf("%w: mcp resource result differs from its admitted target", frame.ErrOutcomeUnknown)
	}
	result, err := value.EncodeJSON(content.Text)
	if err != nil {
		return value.JSON{}, errors.Join(frame.ErrOutcomeUnknown, err)
	}
	return result, nil
}
