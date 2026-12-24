package mcp

import (
	"context"
	"fmt"

	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/runtime/transport"
	"github.com/Tangerg/frame/sdk/go"
	sdk "github.com/Tangerg/go-sdk/mcp"
)

func queryProtocol(name string, advertised func(*sdk.ServerCapabilities) bool, approve func(frame.Method) (operation, error)) Protocol {
	admit := func(_ context.Context, _ *sdk.Client, session *sdk.ClientSession) error {
		return requireCapability(session, name, advertised)
	}
	member := func(_ frame.ExportDeclaration, method frame.Method) (operation, error) {
		if method.Kind() != frame.Query {
			return nil, fmt.Errorf("%w: method %s must be a query", frame.ErrContractMismatch, method.Name())
		}
		return approve(method)
	}
	return Protocol{name: name, bind: func(setup framehost.Setup, metadata transport.ExportMetadata, maximum int) (*sessionBinding, error) {
		return bindSession(setup, metadata, maximum, admit, member)
	}}
}

func requireCapability(session *sdk.ClientSession, name string, advertised func(*sdk.ServerCapabilities) bool) error {
	if capabilities := session.InitializeResult().Capabilities; capabilities == nil || !advertised(capabilities) {
		return fmt.Errorf("%w: the MCP server offers no %s", frame.ErrContractMismatch, name)
	}
	return nil
}
