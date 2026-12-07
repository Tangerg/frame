package mcp

import (
	"context"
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
	_, err := call("other", `{"name":"Frame"}`)
	testcheck.ErrorIs(t, err, frame.ErrContractMismatch, "undeclared member")
	_, err = call(promptMember, `{"name":null}`)
	testcheck.ErrorIs(t, err, frame.ErrContractMismatch, "invalid prompt arguments")
}

const approvedResource = "policy://workspace/checks"
const mismatchedResource = "policy://workspace/invalid-response"
const retainedResourceText = "Required reviews: 2"
const resourceFixture = "FRAME_MCP_RESOURCES_FIXTURE"

func TestTextResourcePeer(t *testing.T) {
	if os.Getenv(resourceFixture) != "1" {
		return
	}
	if err := policyServer().Run(context.Background(), &sdk.StdioTransport{}); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(0)
}

func policyServer() *sdk.Server {
	server := sdk.NewServer(&sdk.Implementation{Name: "policy-source", Version: "1"}, nil)
	for _, uri := range []string{approvedResource, mismatchedResource} {
		server.AddResource(&sdk.Resource{URI: uri, Name: "policy"}, func(_ context.Context, request *sdk.ReadResourceRequest) (*sdk.ReadResourceResult, error) {
			return &sdk.ReadResourceResult{Contents: []*sdk.ResourceContents{{URI: approvedResource, Text: retainedResourceText}}}, nil
		})
	}
	return server
}

func TestTextResourceUsesExactApprovedTargetOnManagedStdio(t *testing.T) {
	read, err := frame.NewMethod[struct{}, string](frame.MethodConfig{Name: "policy", Kind: frame.Query, Target: approvedResource})
	testcheck.NoError(t, err)
	drift, err := frame.NewMethod[struct{}, string](frame.MethodConfig{Name: "drift", Kind: frame.Query, Target: mismatchedResource})
	testcheck.NoError(t, err)
	capability, err := frame.NewCapability("workspace.policy", read.Descriptor(), drift.Descriptor())
	testcheck.NoError(t, err)
	checkExecution(t, TextResources(), capability, func(t *testing.T, dir string) managed.Program {
		executable, err := os.Executable()
		testcheck.NoError(t, err)
		program, err := os.ReadFile(executable)
		testcheck.NoError(t, err)
		return managed.Program{Command: executable, ExecutableDigest: value.Hash(program), Directory: dir,
			Args: []string{"-test.run=^TestTextResourcePeer$"}, Env: append(os.Environ(), resourceFixture+"=1")}
	}, nil, func(ctx context.Context, svc frame.Service, _ string) {
		call := func(member string, raw string) (value.JSON, error) {
			input, err := value.ParseJSON([]byte(raw))
			if err != nil {
				return value.JSON{}, err
			}
			invocation, err := frame.NewQueryInvocation(member, input)
			if err != nil {
				return value.JSON{}, err
			}
			return svc.Invoke(ctx, invocation)
		}
		actual, err := call("policy", "{}")
		expected, _ := value.EncodeJSON(retainedResourceText)
		if err != nil || actual != expected {
			t.Fatalf("approved mcp policy = %v, %v", actual, err)
		}
		_, err = call("policy", `{"uri":"policy://workspace/other"}`)
		testcheck.ErrorIs(t, err, frame.ErrContractMismatch, "the caller selected a different URI")
		_, err = call("drift", "{}")
		testcheck.ErrorIs(t, err, frame.ErrOutcomeUnknown, "a different resource was presented as the requested one")
	})
}
