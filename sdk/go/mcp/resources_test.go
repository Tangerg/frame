package mcp

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go"
	"github.com/Tangerg/frame/sdk/go/managed"
	"github.com/Tangerg/frame/sdk/go/value"
	sdk "github.com/Tangerg/go-sdk/mcp"
)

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
		if _, err := call("policy", `{"uri":"policy://workspace/other"}`); !errors.Is(err, frame.ErrContractMismatch) {
			t.Fatalf("the caller selected a different URI: %v", err)
		}
		if _, err := call("drift", "{}"); !errors.Is(err, frame.ErrOutcomeUnknown) {
			t.Fatalf("a different resource was presented as the requested one: %v", err)
		}
	})
}
