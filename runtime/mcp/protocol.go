package mcp

import (
	"context"
	"fmt"

	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/runtime/transport"
	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
	"github.com/Tangerg/frame/sdk/go/wire"
	sdk "github.com/Tangerg/go-sdk/mcp"
)

// Protocol maps the exports of a unit to one kind of MCP operation. A
// managed.Driver uses it over stdio, an HTTPDriver over HTTPS.
type Protocol struct {
	name string
	bind func(framehost.Setup, transport.ExportMetadata, int) (*sessionBinding, error)
}

// Profile is the profile of units whose MCP server runs as a managed process.
func (p Protocol) Profile() frame.Profile {
	if p.name == "" {
		return ""
	}
	return frame.Profile("mcp-" + p.name)
}

// HTTPProfile is the profile of units whose MCP server is reached over HTTPS.
func (p Protocol) HTTPProfile() frame.Profile {
	if p.name == "" {
		return ""
	}
	return frame.Profile("mcp-http-" + p.name)
}

func (p Protocol) Prepare(setup framehost.Setup, metadata transport.ExportMetadata, maximum int) (transport.Connection, error) {
	if p.bind == nil || !setup.Valid() {
		return nil, fmt.Errorf("%w: a Protocol comes from Tools, TextResources or Prompts, and a Setup from a Host", frame.ErrInvalid)
	}
	if err := wire.ValidateFrameLimit(maximum); err != nil {
		return nil, err
	}
	binding, err := p.bind(setup, metadata, maximum)
	if err != nil {
		return nil, err
	}
	return binding, nil
}

type operation func(context.Context, *sdk.ClientSession, frame.Invocation) (framevalue.JSON, error)
type sessionAdmission func(context.Context, *sdk.Client, *sdk.ClientSession) error

func bindSession(setup framehost.Setup, metadata transport.ExportMetadata, maximum int, admit sessionAdmission, approve func(frame.ExportDeclaration, frame.Method) (operation, error)) (*sessionBinding, error) {
	unit := setup.Unit()
	if len(unit.Imports) != 0 {
		return nil, fmt.Errorf("%w: unit %s must not have imports, because an MCP server cannot call them", frame.ErrContractMismatch, unit.ID)
	}
	binding := &sessionBinding{lifetime: setup.Lifetime(), maximum: maximum, admit: admit}
	for _, export := range unit.Exports {
		capability, err := setup.Capability(export.Contract)
		if err != nil {
			return nil, err
		}
		var members []frame.Implementation
		for _, method := range capability.Methods() {
			call, err := approve(export, method)
			if err != nil {
				return nil, err
			}
			members = append(members, call.implementation(binding, method))
		}
		service, err := frame.Implement(capability, members...)
		if err != nil {
			return nil, err
		}
		binding.values = append(binding.values, metadata.Export(export, service))
	}
	return binding, nil
}

func (call operation) implementation(binding *sessionBinding, method frame.Method) frame.Implementation {
	return method.Handle(func(ctx context.Context, invocation frame.Invocation) (framevalue.JSON, error) {
		return call(ctx, binding.session, invocation)
	})
}
