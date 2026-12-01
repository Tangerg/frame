package mcp

import (
	"context"
	"errors"
	"fmt"
	"net/url"

	"github.com/Tangerg/frame"
	framehost "github.com/Tangerg/frame/host"
	"github.com/Tangerg/frame/process"
	"github.com/Tangerg/frame/value"
	sdk "github.com/Tangerg/go-sdk/mcp"
)

const TextResourcesProfile framehost.Profile = "mcp-text-resources"

// TextResources maps a unary query to the resource URI in its approved contract.
type TextResources struct{}

func (TextResources) Profile() framehost.Profile { return TextResourcesProfile }

func (TextResources) httpProfile() framehost.Profile { return HTTPTextResourcesProfile }

func (p TextResources) bind(setup framehost.Setup, metadata process.ExportMetadata, maximum int) (boundSession, error) {
	return bindQueries(setup, metadata, maximum, p)
}

func (p TextResources) Prepare(setup framehost.Setup, metadata process.ExportMetadata, maximum int) (process.Connection, error) {
	return p.bind(setup, metadata, maximum)
}

func (TextResources) advertised(capabilities *sdk.ServerCapabilities) bool {
	return capabilities.Resources != nil
}

func (TextResources) approve(method *frame.Method) (queryHandler, error) {
	descriptor := method.Descriptor()
	uri, err := url.Parse(descriptor.Target)
	if err != nil || !uri.IsAbs() {
		return nil, fmt.Errorf("%w: mcp resource %q requires an absolute target URI", frame.ErrContractMismatch, descriptor.Name)
	}
	expected, err := frame.NewMethod[struct{}, string](frame.MethodConfig{Name: descriptor.Name, Kind: frame.Query, Target: descriptor.Target})
	if err != nil {
		return nil, err
	}
	if expected.Identity() != method.Identity() {
		return nil, fmt.Errorf("%w: mcp resource %q requires an empty-object query returning text", frame.ErrContractMismatch, descriptor.Name)
	}
	return textResource(descriptor.Target).read, nil
}

type textResource string

func (uri textResource) read(ctx context.Context, session *sdk.ClientSession, _ value.JSON) (value.JSON, error) {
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
