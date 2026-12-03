package mcp

import (
	"context"
	"fmt"

	"github.com/Tangerg/frame"
	framehost "github.com/Tangerg/frame/host"
	"github.com/Tangerg/frame/process"
	sdk "github.com/Tangerg/go-sdk/mcp"
)

func queryProtocol(name string, advertised func(*sdk.ServerCapabilities) bool, approve func(*frame.Method) (operation, error)) Protocol {
	admit := func(_ context.Context, _ *sdk.Client, session *sdk.ClientSession) error {
		if caps := session.InitializeResult().Capabilities; caps == nil || !advertised(caps) {
			return fmt.Errorf("%w: peer omitted the approved mcp capability", frame.ErrContractMismatch)
		}
		return nil
	}
	member := func(_ framehost.ExportDeclaration, method *frame.Method) (operation, error) {
		if method.Kind() != frame.Query || method.Streaming() {
			return nil, fmt.Errorf("%w: mcp member %q must be a unary query", frame.ErrContractMismatch, method.Name())
		}
		return approve(method)
	}
	return Protocol{name: name, bind: func(setup framehost.Setup, metadata process.ExportMetadata, maximum int) (*sessionBinding, error) {
		return bindSession(setup, metadata, maximum, admit, member)
	}}
}
