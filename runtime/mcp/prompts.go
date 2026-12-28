package mcp

import (
	"context"
	"fmt"

	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
	sdk "github.com/Tangerg/go-sdk/mcp"
)

// Prompts maps each query to the MCP prompt that its target names.
func Prompts() Protocol {
	return queryProtocol("prompts", func(caps *sdk.ServerCapabilities) bool { return caps.Prompts != nil }, approvePrompt)
}

func approvePrompt(method frame.Method) (operation, error) {
	if target := method.Target(); target != "" {
		return prompt(target).read, nil
	}
	return nil, fmt.Errorf("%w: the Target of query %s must be the name of a prompt", frame.ErrContractMismatch, method.Name())
}

type prompt string

func (p prompt) read(ctx context.Context, session *sdk.ClientSession, invocation frame.Invocation) (framevalue.JSON, error) {
	var arguments map[string]string
	if err := invocation.Input().Decode(&arguments); err != nil {
		return framevalue.JSON{}, fmt.Errorf("%w: %w", frame.ErrContractMismatch, err)
	}
	if err := frame.ContextError(ctx); err != nil {
		return framevalue.JSON{}, err
	}
	reply, err := session.GetPrompt(ctx, &sdk.GetPromptParams{Name: string(p), Arguments: arguments})
	if err != nil {
		return framevalue.JSON{}, callError(ctx, err)
	}
	if reply.NeedsInput() {
		return framevalue.JSON{}, fmt.Errorf("%w: the prompt %q asked for more input", frame.ErrOutcomeUnknown, string(p))
	}
	result, err := framevalue.EncodeJSON(reply)
	if err != nil {
		return framevalue.JSON{}, fmt.Errorf("%w: %w", frame.ErrOutcomeUnknown, err)
	}
	return result, nil
}
