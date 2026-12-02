package mcp

import (
	"context"
	"errors"
	"fmt"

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

func bindQueries(setup framehost.Setup, metadata process.ExportMetadata, maximum int, mapping queryMapping) (*sessionBinding, error) {
	unit := setup.Unit()
	if len(unit.Imports) != 0 {
		return nil, fmt.Errorf("%w: mcp queries require an export-only unit", frame.ErrContractMismatch)
	}
	c := &sessionBinding{
		lifetime: setup.Lifetime(), maximum: maximum,
		admit: func(_ context.Context, _ *sdk.Client, session *sdk.ClientSession) error {
			if caps := session.InitializeResult().Capabilities; caps == nil || !mapping.advertised(caps) {
				return fmt.Errorf("%w: peer omitted the approved mcp capability", frame.ErrContractMismatch)
			}
			return nil
		},
	}
	for _, export := range unit.Exports {
		capability, err := setup.Capability(export.Contract)
		if err != nil {
			return nil, err
		}
		members := make(map[string]approvedQuery)
		for _, method := range capability.Methods() {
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

type approvedQuery struct {
	method *frame.Method
	invoke queryHandler
}

type queryService struct {
	connection *sessionBinding
	members    map[string]approvedQuery
}

func (s *queryService) Invoke(ctx context.Context, invocation frame.Invocation) (value.JSON, error) {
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
