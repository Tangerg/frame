package mcp

import (
	"context"
	"fmt"

	"github.com/Tangerg/frame/sdk/go"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	"github.com/Tangerg/frame/sdk/go/process"
	"github.com/Tangerg/frame/sdk/go/value"
	sdk "github.com/Tangerg/go-sdk/mcp"
)

// Protocol binds the same approved operations on managed stdio and HTTPS.
type Protocol struct {
	name string
	bind func(framehost.Setup, process.ExportMetadata, int) (*sessionBinding, error)
}

// Profile identifies the managed stdio declaration.
func (p Protocol) Profile() framehost.Profile {
	if p.name == "" {
		return ""
	}
	return framehost.Profile("mcp-" + p.name)
}

// HTTPProfile identifies the streamable HTTPS declaration.
func (p Protocol) HTTPProfile() framehost.Profile {
	if p.name == "" {
		return ""
	}
	return framehost.Profile("mcp-http-" + p.name)
}

func (p Protocol) Prepare(setup framehost.Setup, metadata process.ExportMetadata, maximum int) (process.Connection, error) {
	if p.bind == nil || !setup.Valid() {
		return nil, frame.ErrInvalid
	}
	if err := process.ValidateFrameLimit(maximum); err != nil {
		return nil, err
	}
	binding, err := p.bind(setup, metadata, maximum)
	if err != nil {
		return nil, err
	}
	return binding, nil
}

type operation func(context.Context, *sdk.ClientSession, frame.Invocation) (value.JSON, error)
type sessionAdmission func(context.Context, *sdk.Client, *sdk.ClientSession) error

func bindSession(setup framehost.Setup, metadata process.ExportMetadata, maximum int, admit sessionAdmission, approve func(framehost.ExportDeclaration, frame.Method) (operation, error)) (*sessionBinding, error) {
	unit := setup.Unit()
	if len(unit.Imports) != 0 {
		return nil, fmt.Errorf("%w: standard MCP profiles require an export-only unit", frame.ErrContractMismatch)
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
	return method.Handle(func(ctx context.Context, invocation frame.Invocation) (value.JSON, error) {
		return call(ctx, binding.session, invocation)
	})
}
