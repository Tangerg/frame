package mcp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"

	"github.com/Tangerg/frame"
	framehost "github.com/Tangerg/frame/host"
	"github.com/Tangerg/frame/process"
	"github.com/Tangerg/frame/value"
	sdk "github.com/Tangerg/go-sdk/mcp"
)

const TextResourcesProfile framehost.Profile = "mcp-text-resources"

// TextResources maps a unary query to one exact resource named by its
// descriptor's target. The caller cannot supply a URI to the remote server.
type TextResources struct{}

func (TextResources) Profile() framehost.Profile { return TextResourcesProfile }

func (TextResources) Prepare(setup framehost.Setup, metadata process.ExportMetadata, maximum int) (process.Connection, error) {
	if !setup.Valid() {
		return nil, frame.ErrInvalid
	}
	if err := process.ValidateFrameLimit(maximum); err != nil {
		return nil, err
	}
	unit := setup.Unit()
	if len(unit.Imports) != 0 {
		return nil, fmt.Errorf("%w: mcp text resources cannot implement Frame imports", frame.ErrContractMismatch)
	}
	connection := &resourceConnection{maximum: maximum}
	for _, declaration := range unit.Exports {
		capability, err := setup.Capability(declaration.Contract)
		if err != nil {
			return nil, err
		}
		service := &resourceService{connection: connection, members: make(map[string]resourceMember)}
		for _, descriptor := range capability.Descriptor().Methods {
			method, _ := capability.Method(descriptor.Name)
			locator, err := url.Parse(descriptor.Target)
			if err != nil || !locator.IsAbs() {
				return nil, fmt.Errorf("%w: mcp resource %q needs an absolute target URI", frame.ErrContractMismatch, descriptor.Name)
			}
			expected, err := frame.NewMethod[struct{}, string](frame.MethodConfig{Name: descriptor.Name, Kind: frame.Query, Target: descriptor.Target})
			if err != nil {
				return nil, err
			}
			if expected.Identity() != method.Identity() {
				return nil, fmt.Errorf("%w: mcp resource %q must be an empty-object query returning text", frame.ErrContractMismatch, descriptor.Name)
			}
			service.members[descriptor.Name] = resourceMember{uri: descriptor.Target, method: method}
		}
		connection.values = append(connection.values, metadata.Export(declaration, service))
	}
	return connection, nil
}

type resourceConnection struct {
	maximum int
	values  []framehost.ExportValue
	session *sdk.ClientSession
}

func (c *resourceConnection) Connect(ctx context.Context, channel io.ReadWriteCloser) ([]framehost.ExportValue, error) {
	session, err := connect(ctx, channel, c.maximum, nil)
	if err != nil {
		return nil, err
	}
	c.session = session
	capabilities := session.InitializeResult().Capabilities
	if capabilities == nil || capabilities.Resources == nil {
		return nil, fmt.Errorf("%w: peer has no mcp resources capability", frame.ErrContractMismatch)
	}
	return c.values, nil
}

func (c *resourceConnection) Close(context.Context) error {
	if c.session != nil {
		return c.session.Close()
	}
	return nil
}

type resourceMember struct {
	uri    string
	method *frame.Method
}

type resourceService struct {
	connection *resourceConnection
	members    map[string]resourceMember
}

func (s *resourceService) Invoke(ctx context.Context, invocation frame.Invocation) (value.JSON, error) {
	member, found := s.members[invocation.Member()]
	if !found {
		return value.JSON{}, frame.ErrContractMismatch
	}
	if err := member.method.ValidateInvocation(invocation); err != nil {
		return value.JSON{}, errors.Join(frame.ErrContractMismatch, err)
	}
	if err := frame.ContextError(ctx); err != nil {
		return value.JSON{}, err
	}
	reply, err := s.connection.session.ReadResource(ctx, &sdk.ReadResourceParams{URI: member.uri})
	if err != nil {
		return value.JSON{}, errors.Join(frame.ErrOutcomeUnknown, err, frame.ContextError(ctx))
	}
	if reply.NeedsInput() || len(reply.Contents) != 1 || reply.Contents[0] == nil {
		return value.JSON{}, fmt.Errorf("%w: mcp read requires one text result", frame.ErrOutcomeUnknown)
	}
	content := reply.Contents[0]
	if content.URI != member.uri || content.Blob != nil {
		return value.JSON{}, fmt.Errorf("%w: mcp resource result differs from its admitted target", frame.ErrOutcomeUnknown)
	}
	result, err := value.EncodeJSON(content.Text)
	if err != nil {
		return value.JSON{}, errors.Join(frame.ErrOutcomeUnknown, err)
	}
	return result, nil
}
