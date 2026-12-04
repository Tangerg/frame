package mcp

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go"
	"github.com/Tangerg/frame/sdk/go/managed"
	"github.com/Tangerg/frame/sdk/go/value"
	sdk "github.com/Tangerg/go-sdk/mcp"
)

const (
	promptFixture = "FRAME_MCP_PROMPTS_FIXTURE"
	promptTarget  = "welcome"
	promptMember  = "render"
	promptLarge   = "large-response"
)

func promptCapability(t *testing.T) *frame.Capability {
	t.Helper()
	capability, err := frame.NewCapability("author.welcome", frame.MethodDescriptor{
		Name: promptMember, Kind: frame.Query, Target: promptTarget,
		Input:  []byte(`{"type":"object","properties":{"name":{"type":"string"}},"required":["name"],"additionalProperties":false}`),
		Output: []byte(`{"type":"object","properties":{"messages":{"type":"array","minItems":1}},"required":["messages"]}`),
	})
	testcheck.NoError(t, err)
	return capability
}

func welcomeServer() *sdk.Server {
	server := sdk.NewServer(&sdk.Implementation{Name: "welcome", Version: "1"}, nil)
	server.AddPrompt(&sdk.Prompt{Name: promptTarget, Arguments: []*sdk.PromptArgument{{Name: "name", Required: true}}},
		func(_ context.Context, request *sdk.GetPromptRequest) (*sdk.GetPromptResult, error) {
			name := request.Params.Arguments["name"]
			greeting := "Hello, " + name
			if name == promptLarge {
				greeting = strings.Repeat(greeting, 1024)
			}
			return &sdk.GetPromptResult{Messages: []*sdk.PromptMessage{{Role: "user", Content: &sdk.TextContent{Text: greeting}}}}, nil
		})
	return server
}

func TestPromptPeer(t *testing.T) {
	if os.Getenv(promptFixture) != "1" {
		return
	}
	if err := welcomeServer().Run(context.Background(), &sdk.StdioTransport{}); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(0)
}

func TestApprovedPromptOnManagedStdio(t *testing.T) {
	checkExecution(t, Prompts(), promptCapability(t), func(t *testing.T, dir string) managed.Program {
		executable, err := os.Executable()
		testcheck.NoError(t, err)
		program, err := os.ReadFile(executable)
		testcheck.NoError(t, err)
		return managed.Program{Command: executable, ExecutableDigest: value.Hash(program), Directory: dir,
			Args: []string{"-test.run=^TestPromptPeer$"}, Env: append(os.Environ(), promptFixture+"=1")}
	}, nil, func(ctx context.Context, svc frame.Service, _ string) { verifyPrompt(t, ctx, svc) })
}

func verifyPrompt(t *testing.T, ctx context.Context, service frame.Service) {
	t.Helper()
	call := func(member, raw string) (value.JSON, error) {
		data, err := value.ParseJSON([]byte(raw))
		testcheck.NoError(t, err)
		return service.Invoke(ctx, queryInvocation(t, member, data))
	}
	if reply, err := call(promptMember, `{"name":"Frame"}`); err != nil || !strings.Contains(reply.String(), `"text":"Hello, Frame"`) {
		t.Fatalf("approved prompt: %s, %v", reply, err)
	}
	if _, err := call("other", `{"name":"Frame"}`); !errors.Is(err, frame.ErrContractMismatch) {
		t.Fatalf("undeclared member: %v", err)
	}
	if _, err := call(promptMember, `{"name":null}`); !errors.Is(err, frame.ErrContractMismatch) {
		t.Fatalf("invalid prompt arguments: %v", err)
	}
}
