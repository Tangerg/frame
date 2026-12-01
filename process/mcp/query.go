package mcp

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/Tangerg/frame"
	framehost "github.com/Tangerg/frame/host"
	"github.com/Tangerg/frame/process"
	"github.com/Tangerg/frame/value"
	sdk "github.com/Tangerg/go-sdk/mcp"
)

type queryMapping interface {
	approve(*frame.Method) (queryHandler, error)
	advertised(*sdk.ServerCapabilities) bool
}

type queryHandler func(context.Context, *sdk.ClientSession, value.JSON) (value.JSON, error)

type queryConnection struct {
	maximum int
	mapping queryMapping
	session *sdk.ClientSession
	values  []framehost.ExportValue
}

func bindQueries(setup framehost.Setup, metadata process.ExportMetadata, maximum int, mapping queryMapping) (boundSession, error) {
	if !setup.Valid() {
		return nil, frame.ErrInvalid
	}
	if err := process.ValidateFrameLimit(maximum); err != nil {
		return nil, err
	}
	unit := setup.Unit()
	if len(unit.Imports) != 0 {
		return nil, fmt.Errorf("%w: mcp queries require an export-only unit", frame.ErrContractMismatch)
	}
	c := &queryConnection{maximum: maximum, mapping: mapping}
	for _, export := range unit.Exports {
		capability, err := setup.Capability(export.Contract)
		if err != nil {
			return nil, err
		}
		members := make(map[string]approvedQuery)
		for _, descriptor := range capability.Descriptor().Methods {
			method, _ := capability.Method(descriptor.Name)
			if method.Kind() != frame.Query || method.Streaming() {
				return nil, fmt.Errorf("%w: mcp member %q must be a unary query", frame.ErrContractMismatch, method.Name())
			}
			invoke, err := mapping.approve(method)
			if err != nil {
				return nil, err
			}
			members[method.Name()] = approvedQuery{method, invoke}
		}
		c.values = append(c.values, metadata.Export(export, &queryService{connection: c, members: members}))
	}
	return c, nil
}

func (c *queryConnection) Connect(ctx context.Context, channel io.ReadWriteCloser) ([]framehost.ExportValue, error) {
	transport, err := NewTransport(channel, c.maximum)
	if err != nil {
		return nil, err
	}
	return c.open(ctx, transport)
}

func (c *queryConnection) open(ctx context.Context, transport sdk.Transport) ([]framehost.ExportValue, error) {
	session, err := connectSession(ctx, transport, nil)
	if err != nil {
		return nil, err
	}
	c.session = session
	if caps := session.InitializeResult().Capabilities; caps == nil || !c.mapping.advertised(caps) {
		return nil, fmt.Errorf("%w: peer omitted the approved mcp capability", frame.ErrContractMismatch)
	}
	return c.values, nil
}

func (c *queryConnection) Close(context.Context) error {
	if c.session == nil {
		return nil
	}
	return c.session.Close()
}

type approvedQuery struct {
	method *frame.Method
	invoke queryHandler
}

type queryService struct {
	connection *queryConnection
	members    map[string]approvedQuery
}

func (s *queryService) Invoke(ctx context.Context, invocation frame.Invocation) (value.JSON, error) {
	if value.IsNil(ctx) {
		return value.JSON{}, frame.ErrInvalid
	}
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
	result, err := member.invoke(ctx, s.connection.session, invocation.Input())
	if err != nil {
		return value.JSON{}, err
	}
	if err := member.method.ValidateOutput(result.Bytes()); err != nil {
		return value.JSON{}, errors.Join(frame.ErrOutcomeUnknown, err)
	}
	return result, nil
}
