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

const PromptsProfile framehost.Profile = "mcp-prompts"

// Prompts maps a unary query to the prompt named in its approved contract.
type Prompts struct{}

func (Prompts) Profile() framehost.Profile { return PromptsProfile }

func (Prompts) httpProfile() framehost.Profile { return HTTPPromptsProfile }

func (p Prompts) bind(setup framehost.Setup, metadata process.ExportMetadata, maximum int) (boundSession, error) {
	return bindQueries(setup, metadata, maximum, p)
}

func (p Prompts) Prepare(setup framehost.Setup, metadata process.ExportMetadata, maximum int) (process.Connection, error) {
	return p.bind(setup, metadata, maximum)
}

func (Prompts) advertised(capabilities *sdk.ServerCapabilities) bool {
	return capabilities.Prompts != nil
}

func (Prompts) approve(method *frame.Method) (queryHandler, error) {
	if target := method.Descriptor().Target; target != "" {
		return prompt(target).read, nil
	}
	return nil, fmt.Errorf("%w: mcp query %q needs an exact prompt target", frame.ErrContractMismatch, method.Name())
}

type prompt string

func (p prompt) read(ctx context.Context, session *sdk.ClientSession, input value.JSON) (value.JSON, error) {
	var supplied map[string]*string
	if err := input.Decode(&supplied); err != nil {
		return value.JSON{}, errors.Join(frame.ErrContractMismatch, err)
	}
	arguments := make(map[string]string, len(supplied))
	for name, argument := range supplied {
		if argument == nil {
			return value.JSON{}, fmt.Errorf("%w: mcp prompt arguments must be strings", frame.ErrContractMismatch)
		}
		arguments[name] = *argument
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
