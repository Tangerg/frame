package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"testing"
	"time"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go"
	"github.com/Tangerg/frame/sdk/go/value"
	sdk "github.com/Tangerg/go-sdk/mcp"
)

func connectedToolService(t *testing.T, binding *sessionBinding, form ToolResult, methods ...*frame.Method) frame.Service {
	t.Helper()
	var descriptors []frame.MethodDescriptor
	var members []frame.Implementation
	for _, method := range methods {
		descriptors = append(descriptors, method.Descriptor())
		members = append(members, operation(form.call).implementation(binding, method))
	}
	capability, err := frame.NewCapability("test.tools", descriptors...)
	testcheck.NoError(t, err)
	service, err := frame.Implement(capability, members...)
	testcheck.NoError(t, err)
	return service
}

func toolWireService(t *testing.T, result string, form ToolResult, outputSchema string) frame.Service {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	t.Cleanup(cancel)
	client, peer := net.Pipe()
	t.Cleanup(func() { _ = peer.Close() })
	go func() {
		scanner := bufio.NewScanner(peer)
		for scanner.Scan() {
			var request struct {
				Method string          `json:"method"`
				ID     json.RawMessage `json:"id"`
			}
			if json.Unmarshal(scanner.Bytes(), &request) != nil {
				return
			}
			if len(request.ID) == 0 {
				continue
			}
			switch request.Method {
			case "server/discover":
				_, _ = fmt.Fprintf(peer, "{\"jsonrpc\":\"2.0\",\"id\":%s,\"error\":{\"code\":-32601,\"message\":\"unsupported\"}}\n", request.ID)
			case "initialize":
				_, _ = fmt.Fprintf(peer, "{\"jsonrpc\":\"2.0\",\"id\":%s,\"result\":{\"protocolVersion\":\"2025-11-25\",\"capabilities\":{\"tools\":{}},\"serverInfo\":{\"name\":\"raw-tool\",\"version\":\"1\"}}}\n", request.ID)
			case "tools/call":
				_, _ = fmt.Fprintf(peer, "{\"jsonrpc\":\"2.0\",\"id\":%s,\"result\":%s}\n", request.ID, result)
			}
		}
	}()
	conn := connectToolClient(t, ctx, client)
	method, err := frame.AdmitMethod(frame.MethodDescriptor{Name: "write", Kind: frame.Command, Input: []byte(`{"type":"object","additionalProperties":false}`), Output: []byte(outputSchema)})
	testcheck.NoError(t, err)
	return connectedToolService(t, conn, form, method)
}

func TestToolResultRequiresOriginalContentArray(t *testing.T) {
	for _, result := range []string{"null", `{}`, `{"content":null}`, `{"content":{}}`, `{"Content":[]}`, `{"content":[],"isError":null}`, `{"content":[],"_meta":null}`} {
		t.Run(result, func(t *testing.T) {
			service := toolWireService(t, result, EnvelopeResult, `{"type":"object","required":["content"]}`)
			input, _ := value.ParseJSON([]byte(`{}`))
			_, err := service.Invoke(t.Context(), commandInvocation(t, "original-command", "write", input))
			if !errors.Is(err, frame.ErrOutcomeUnknown) {
				t.Fatalf("invalid original result became success: %v", err)
			}
		})
	}
}

func TestToolResultExtensionsCannotChangeOutcomeClassification(t *testing.T) {
	const result = `{"content":[],"isError":false,"IsError":true,"ResultType":"input_required"}`
	service := toolWireService(t, result, EnvelopeResult, `{"type":"object","required":["content"]}`)
	input, _ := value.ParseJSON([]byte(`{}`))
	reply, err := service.Invoke(t.Context(), commandInvocation(t, "original-command", "write", input))
	want, _ := value.ParseJSON([]byte(result))
	if err != nil || reply != want {
		t.Fatalf("extension changed result classification: %s %v", reply.String(), err)
	}
}

func TestToolResultAdmitsNegotiatedCompleteEnvelope(t *testing.T) {
	method, err := frame.AdmitMethod(frame.MethodDescriptor{
		Name: "read", Kind: frame.Query, Input: []byte(`{"type":"object","additionalProperties":false}`),
		Output: []byte(`{"type":"object","required":["content","resultType"],"properties":{"resultType":{"const":"complete"}}}`),
	})
	testcheck.NoError(t, err)
	server := sdk.NewServer(&sdk.Implementation{Name: "full-result-version", Version: "1"}, nil)
	server.AddTool(&sdk.Tool{
		Name: method.Name(), InputSchema: json.RawMessage(method.Descriptor().Input), OutputSchema: json.RawMessage(method.Descriptor().Output),
		Annotations: &sdk.ToolAnnotations{ReadOnlyHint: true},
	}, func(context.Context, *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: "result"}}}, nil
	})
	service, err := connectCatalogOverPipe(t, t.Context(), server, method, 1, EnvelopeResult)
	testcheck.NoError(t, err)
	reply, err := service.Invoke(t.Context(), catalogInvocation(t, method))
	if err != nil {
		t.Fatalf("negotiated result was rejected: %s %v", reply.String(), err)
	}
}

func TestToolResultRetainsEnvelopeExtensions(t *testing.T) {
	const result = `{"content":[{"type":"text","text":"ok","vendor":{"exact":9007199254740993}}],"runId":"original-run","isError":false}`
	service := toolWireService(t, result, EnvelopeResult, `{"type":"object","required":["content","runId"],"properties":{"content":{"type":"array"},"runId":{"type":"string"}}}`)
	input, _ := value.ParseJSON([]byte(`{}`))
	reply, err := service.Invoke(t.Context(), commandInvocation(t, "original-command", "write", input))
	want, _ := value.ParseJSON([]byte(result))
	if err != nil || reply != want {
		t.Fatalf("full result changed original fields: %s %v", reply.String(), err)
	}
}

func TestToolErrorRetainsOriginalEnvelope(t *testing.T) {
	const result = `{"content":[],"isError":true,"runId":"refused-run"}`
	service := toolWireService(t, result, StructuredResult, `{"type":"string"}`)
	input, _ := value.ParseJSON([]byte(`{}`))
	_, err := service.Invoke(t.Context(), commandInvocation(t, "original-command", "write", input))
	reported, ok := errors.AsType[*ToolError](err)
	want, _ := value.ParseJSON([]byte(result))
	if !ok || reported.Result != want {
		t.Fatalf("tool error lost original result: %v", err)
	}
}
