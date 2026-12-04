package mcp

import (
	"context"
	"encoding/json"
	"net"
	"testing"
	"time"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go"
	"github.com/Tangerg/frame/sdk/go/value"
	sdk "github.com/Tangerg/go-sdk/mcp"
)

func TestStandardToolRequestsCarryOnlyOriginalCommandIdentity(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	server := sdk.NewServer(&sdk.Implementation{Name: "identity-test", Version: "1"}, nil)
	observed := make(chan sdk.Meta, 1)
	var methods []*frame.Method
	for _, kind := range []frame.MethodKind{frame.Query, frame.Command} {
		method, err := frame.AdmitMethod(frame.MethodDescriptor{Name: string(kind), Kind: kind, Input: []byte(`{"type":"object","additionalProperties":false}`), Output: []byte(`{"type":"string"}`)})
		testcheck.NoError(t, err)
		methods = append(methods, method)
		server.AddTool(&sdk.Tool{Name: method.Name(), InputSchema: json.RawMessage(method.Descriptor().Input)}, func(_ context.Context, request *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
			observed <- request.Params.Meta
			return &sdk.CallToolResult{StructuredContent: "ok"}, nil
		})
	}
	clientPipe, serverPipe := net.Pipe()
	serverSession, err := server.Connect(ctx, &sdk.IOTransport{Reader: serverPipe, Writer: serverPipe}, nil)
	testcheck.NoError(t, err)
	t.Cleanup(func() { _ = serverSession.Close() })
	service := connectedToolService(t, connectToolClient(t, ctx, clientPipe), StructuredResult, methods...)
	input, err := value.ParseJSON([]byte(`{}`))
	testcheck.NoError(t, err)
	for _, invocation := range []frame.Invocation{
		queryInvocation(t, string(frame.Query), input),
		commandInvocation(t, "original-身份", string(frame.Command), input),
	} {
		reply, err := service.Invoke(ctx, invocation)
		if err != nil || reply.String() != `"ok"` {
			t.Fatalf("tool result: %s %v", reply.String(), err)
		}
		metadata := <-observed
		raw, present := metadata[commandIDMetadataKey]
		if invocation.Kind() == frame.Query {
			if present {
				t.Fatal("query acquired a command identity")
			}
			continue
		}
		var commandID string
		if !present || json.Unmarshal(raw, &commandID) != nil || commandID != invocation.CommandID() {
			t.Fatalf("MCP metadata lost original command identity: %s", raw)
		}
	}
}
