package mcp

import (
	"context"
	"errors"
	"fmt"

	"github.com/Tangerg/frame/sdk/go"
	"github.com/Tangerg/frame/sdk/go/value"
	sdk "github.com/Tangerg/go-sdk/mcp"
)

// Prompts maps a unary query to the prompt named in its approved contract.
func Prompts() Protocol {
	return queryProtocol("prompts", func(caps *sdk.ServerCapabilities) bool { return caps.Prompts != nil }, approvePrompt)
}

func approvePrompt(method *frame.Method) (operation, error) {
	if target := method.Target(); target != "" {
		return prompt(target).read, nil
	}
	return nil, fmt.Errorf("%w: mcp query %q needs an exact prompt target", frame.ErrContractMismatch, method.Name())
}

type prompt string

func (p prompt) read(ctx context.Context, session *sdk.ClientSession, invocation frame.Invocation) (value.JSON, error) {
	var arguments map[string]string
	if err := invocation.Input().Decode(&arguments); err != nil {
		return value.JSON{}, errors.Join(frame.ErrContractMismatch, err)
	}
	if err := frame.ContextError(ctx); err != nil {
		return value.JSON{}, err
	}
	reply, err := session.GetPrompt(ctx, &sdk.GetPromptParams{Name: string(p), Arguments: arguments})
	if err != nil {
		return value.JSON{}, errors.Join(frame.ErrOutcomeUnknown, err, frame.ContextError(ctx))
	}
	if reply.NeedsInput() || reply.Messages == nil {
		return value.JSON{}, fmt.Errorf("%w: mcp prompt requires a messages array in one response", frame.ErrOutcomeUnknown)
	}
	result, err := sdkValue(reply)
	if err != nil {
		return value.JSON{}, errors.Join(frame.ErrOutcomeUnknown, err)
	}
	return result, nil
}
