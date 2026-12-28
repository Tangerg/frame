package mcp

import (
	"bufio"
	"context"
	jsonv1 "encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Tangerg/frame/internal/testcheck"
	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/runtime/managed"
	"github.com/Tangerg/frame/runtime/sqlite"
	"github.com/Tangerg/frame/runtime/transport"
	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
	sdk "github.com/Tangerg/go-sdk/mcp"
)

const inputSchema = `{"type":"object","additionalProperties":false,"properties":{"action":{"type":"string"}}}`
const outputSchema = `{"type":"object","required":["n"],"properties":{"n":{"type":"integer"}}}`
const exactResult = `{"n":9007199254740993}`

func TestStdioPeer(t *testing.T) {
	dir := os.Getenv("FRAME_MCP_TOOLS_FIXTURE")
	if dir == "" {
		return
	}
	server := sdk.NewServer(&sdk.Implementation{Name: "third-party", Version: "1"}, &sdk.ServerOptions{PageSize: 1})
	schema := outputSchema
	if os.Getenv("FRAME_MCP_SCHEMA_DRIFT") == "1" {
		schema = `{"type":"object"}`
	}
	server.AddTool(&sdk.Tool{Name: "read", InputSchema: jsonv1.RawMessage(inputSchema), OutputSchema: jsonv1.RawMessage(schema), Annotations: &sdk.ToolAnnotations{ReadOnlyHint: true}},
		func(ctx context.Context, req *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
			var args struct{ Action string }
			if err := jsonv1.Unmarshal(req.Params.Arguments, &args); err != nil {
				return nil, err
			}
			switch args.Action {
			case "fail":
				return &sdk.CallToolResult{IsError: true, Content: []sdk.Content{&sdk.TextContent{Text: "tool declined"}}}, nil
			case "invalid":
				return &sdk.CallToolResult{StructuredContent: map[string]string{"n": "bad"}}, nil
			case "wait":
				if err := os.WriteFile(filepath.Join(dir, "entered"), nil, 0o600); err != nil {
					return nil, err
				}
				<-ctx.Done()
				if err := os.WriteFile(filepath.Join(dir, "canceled"), nil, 0o600); err != nil {
					return nil, err
				}
				return nil, ctx.Err()
			default:
				return &sdk.CallToolResult{StructuredContent: jsonv1.RawMessage(exactResult)}, nil
			}
		})
	for _, name := range []string{"text", "secret"} {
		server.AddTool(&sdk.Tool{Name: name, InputSchema: jsonv1.RawMessage(inputSchema)}, func(context.Context, *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
			if name == "secret" {
				_ = os.WriteFile(filepath.Join(dir, "leaked"), nil, 0o600)
			}
			return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: name}}}, nil
		})
	}
	if err := server.Run(context.Background(), &sdk.StdioTransport{}); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(0)
}

func TestToolsOnApprovedRunner(t *testing.T) {
	for _, tc := range []struct {
		name  string
		pages int
		drift bool
		want  error
	}{
		{"call", 4, false, nil}, {"catalog-budget", 1, false, frame.ErrCapacity}, {"schema-drift", 4, true, frame.ErrContractMismatch},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			capability, err := frame.AdmitCapability(frame.CapabilityDescriptor{
				Protocol: frame.CapabilityProtocol, Reference: "thirdparty",
				Methods: []frame.MethodDescriptor{
					{Name: "read", Kind: frame.Query, Input: []byte(inputSchema), Output: []byte(outputSchema)},
					{Name: "text", Kind: frame.Command, Input: []byte(inputSchema), Output: []byte(`{"type":"object","required":["content"]}`)},
				},
			})
			testcheck.NoError(t, err)
			p := Tools(ToolConfig{MaxCatalogPages: tc.pages, Result: func(_ frame.ExportDeclaration, name string) ToolResult { return resultWhen(name == "text") }})
			checkExecution(t, p, capability, func(t *testing.T, dir string) managed.Program {
				executable, err := os.Executable()
				testcheck.NoError(t, err)
				binary, err := os.ReadFile(executable)
				testcheck.NoError(t, err)
				env := append(os.Environ(), "FRAME_MCP_TOOLS_FIXTURE="+dir)
				if tc.drift {
					env = append(env, "FRAME_MCP_SCHEMA_DRIFT=1")
				}
				return managed.Program{Command: executable, ExecutableDigest: framevalue.Hash(binary), Env: env, Args: []string{"-test.run=^TestStdioPeer$"}, Directory: dir}
			}, tc.want, func(ctx context.Context, svc frame.Service, dir string) { verifyCalls(ctx, t, svc, dir) })
		})
	}
}

func verifyCalls(ctx context.Context, t *testing.T, svc frame.Service, dir string) {
	t.Helper()
	call := func(ctx context.Context, name, args string) (framevalue.JSON, error) {
		in, err := framevalue.ParseJSON([]byte(args))
		testcheck.NoError(t, err)
		return svc.Invoke(ctx, queryInvocation(t, name, in))
	}
	reply, err := call(ctx, "read", "{}")
	if err != nil || reply.String() != exactResult {
		t.Fatalf("large integer: %s %v", reply, err)
	}
	input, err := framevalue.ParseJSON([]byte(`{}`))
	testcheck.NoError(t, err)
	reply, err = svc.Invoke(ctx, commandInvocation(t, "original-text", "text", input))
	if err != nil || !strings.Contains(reply.String(), `"text":"text"`) {
		t.Fatalf("text result: %s %v", reply, err)
	}
	_, err = call(ctx, "secret", "{}")
	testcheck.ErrorIs(t, err, frame.ErrContractMismatch, "undeclared tool")
	_, err = os.Stat(filepath.Join(dir, "leaked"))
	testcheck.ErrorIs(t, err, os.ErrNotExist, "undeclared tool ran")
	_, err = call(ctx, "read", `{"unexpected":true}`)
	testcheck.ErrorIs(t, err, frame.ErrContractMismatch, "invalid input")
	var reported *ToolError
	if _, err := call(ctx, "read", `{"action":"fail"}`); !errors.As(err, &reported) || !strings.Contains(reported.Result.String(), "tool declined") {
		t.Fatalf("explicit tool failure: %v", err)
	}
	_, err = call(ctx, "read", `{"action":"invalid"}`)
	testcheck.ErrorIs(t, err, frame.ErrOutcomeUnknown, "invalid output")
	request, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := call(request, "read", `{"action":"wait"}`); done <- err }()
	awaitMarker(ctx, t, filepath.Join(dir, "entered"))
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) || !errors.Is(err, frame.ErrOutcomeUnknown) {
		t.Fatalf("canceled dispatched call: %v", err)
	}
	awaitMarker(ctx, t, filepath.Join(dir, "canceled"))
}

func awaitMarker(ctx context.Context, t *testing.T, path string) {
	t.Helper()
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	for {
		if _, err := os.Stat(path); err == nil {
			return
		} else if !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		testcheck.Await(ctx, t, tick.C, "tick.C")
	}
}

func TestToolCannotWeakenApprovedContract(t *testing.T) {
	method, err := frame.AdmitMethod(frame.MethodDescriptor{Name: "read", Kind: frame.Query, Input: []byte(inputSchema), Output: []byte(outputSchema)})
	testcheck.NoError(t, err)
	required := make(toolRequirements)
	testcheck.NoError(t, required.admit("service", method, StructuredResult))
	tool := sdk.Tool{Name: "read", InputSchema: jsonv1.RawMessage(inputSchema), OutputSchema: jsonv1.RawMessage(outputSchema)}
	testcheck.ErrorIs(t, required[method.Name()].bind(&tool), frame.ErrContractMismatch, "missing read-only hint")
	tool.Annotations = &sdk.ToolAnnotations{ReadOnlyHint: true}
	tool.OutputSchema = nil
	testcheck.ErrorIs(t, required[method.Name()].bind(&tool), frame.ErrContractMismatch, "downgraded structured output")
	fullResult := make(toolRequirements)
	testcheck.NoError(t, fullResult.admit("service", method, EnvelopeResult))
	testcheck.ErrorIs(t, fullResult[method.Name()].bind(&tool), nil, "host-selected result envelope")
}

func resultWhen(envelope bool) ToolResult {
	if envelope {
		return EnvelopeResult
	}
	return StructuredResult
}

func TestStandardToolRequestsCarryOnlyOriginalCommandIdentity(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	server := sdk.NewServer(&sdk.Implementation{Name: "identity-test", Version: "1"}, nil)
	observed := make(chan sdk.Meta, 1)
	var methods []frame.Method
	for _, kind := range []frame.MethodKind{frame.Query, frame.Command} {
		method, err := frame.AdmitMethod(frame.MethodDescriptor{Name: string(kind), Kind: kind, Input: []byte(`{"type":"object","additionalProperties":false}`), Output: []byte(`{"type":"string"}`)})
		testcheck.NoError(t, err)
		methods = append(methods, method)
		server.AddTool(&sdk.Tool{Name: method.Name(), InputSchema: method.Descriptor().Input}, func(_ context.Context, request *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
			observed <- request.Params.Meta
			return &sdk.CallToolResult{StructuredContent: "ok"}, nil
		})
	}
	clientPipe, serverPipe := net.Pipe()
	serverSession, err := server.Connect(ctx, &sdk.IOTransport{Reader: serverPipe, Writer: serverPipe}, nil)
	testcheck.NoError(t, err)
	t.Cleanup(func() { _ = serverSession.Close() })
	service := connectedToolService(t, connectToolClient(ctx, t, clientPipe), StructuredResult, methods...)
	input, err := framevalue.ParseJSON([]byte(`{}`))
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
		if !present || jsonv1.Unmarshal(raw, &commandID) != nil || commandID != invocation.CommandID() {
			t.Fatalf("MCP metadata lost original command identity: %s", raw)
		}
	}
}

func connectedToolService(t *testing.T, binding *sessionBinding, form ToolResult, methods ...frame.Method) frame.Service {
	t.Helper()
	var members []frame.Implementation
	for _, method := range methods {
		members = append(members, operation(form.call).implementation(binding, method))
	}
	capability, err := frame.NewCapability("test.tools", methods...)
	testcheck.NoError(t, err)
	service, err := frame.Implement(capability, members...)
	testcheck.NoError(t, err)
	return service
}

func toolWireService(t *testing.T, version, result string, form ToolResult, outputSchema string) frame.Service {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	t.Cleanup(cancel)
	client, peer := net.Pipe()
	t.Cleanup(func() { _ = peer.Close() })
	go func() {
		scanner := bufio.NewScanner(peer)
		for scanner.Scan() {
			var request struct {
				Method string            `json:"method"`
				ID     jsonv1.RawMessage `json:"id"`
			}
			if jsonv1.Unmarshal(scanner.Bytes(), &request) != nil {
				return
			}
			if len(request.ID) == 0 {
				continue
			}
			switch request.Method {
			case "server/discover":
				if version == "2026-07-28" {
					_, _ = fmt.Fprintf(peer, `{"jsonrpc":"2.0","id":%s,"result":{"supportedVersions":[%q],"capabilities":{"tools":{}},"_meta":{"io.modelcontextprotocol/serverInfo":{"name":"raw-tool","version":"1"}}}}`+"\n", request.ID, version)
					continue
				}
				_, _ = fmt.Fprintf(peer, "{\"jsonrpc\":\"2.0\",\"id\":%s,\"error\":{\"code\":-32601,\"message\":\"unsupported\"}}\n", request.ID)
			case "initialize":
				_, _ = fmt.Fprintf(peer, "{\"jsonrpc\":\"2.0\",\"id\":%s,\"result\":{\"protocolVersion\":\"2025-11-25\",\"capabilities\":{\"tools\":{}},\"serverInfo\":{\"name\":\"raw-tool\",\"version\":\"1\"}}}\n", request.ID)
			case "tools/call":
				_, _ = fmt.Fprintf(peer, "{\"jsonrpc\":\"2.0\",\"id\":%s,\"result\":%s}\n", request.ID, result)
			}
		}
	}()
	conn := connectToolClient(ctx, t, client)
	if negotiated := conn.session.InitializeResult().ProtocolVersion; negotiated != version {
		t.Fatalf("negotiated %q, want %q", negotiated, version)
	}
	method, err := frame.AdmitMethod(frame.MethodDescriptor{Name: "write", Kind: frame.Command, Input: []byte(`{"type":"object","additionalProperties":false}`), Output: []byte(outputSchema)})
	testcheck.NoError(t, err)
	return connectedToolService(t, conn, form, method)
}

func TestStructuredResultUsesNegotiatedOutput(t *testing.T) {
	input, _ := framevalue.ParseJSON([]byte(`{}`))
	for _, test := range []struct {
		version, result, want string
	}{
		{version: "2025-11-25", result: `{"content":[],"structuredContent":{"count":9007199254740993}}`, want: `{"count":9007199254740993}`},
		{version: "2026-07-28", result: `{"resultType":"complete","content":[],"structuredContent":null}`, want: `null`},
	} {
		service := toolWireService(t, test.version, test.result, StructuredResult, `{"type":["object","null"]}`)
		reply, err := service.Invoke(t.Context(), commandInvocation(t, "original-command", "write", input))
		want, _ := framevalue.ParseJSON([]byte(test.want))
		if err != nil || reply != want {
			t.Fatalf("structured result %s: got %s, %v", test.result, reply.String(), err)
		}
	}
}

func TestBothProjectionsRejectInvalidNegotiatedResults(t *testing.T) {
	input, _ := framevalue.ParseJSON([]byte(`{}`))
	for _, test := range []struct {
		version, result string
	}{
		{"2025-11-25", `{"structuredContent":{"count":9007199254740993}}`},
		{"2025-11-25", `{"content":[],"structuredContent":null}`},
		{"2026-07-28", `{"resultType":"complete","structuredContent":null}`},
		{"2026-07-28", `{"content":[],"structuredContent":{}}`},
	} {
		for _, form := range []ToolResult{EnvelopeResult, StructuredResult} {
			service := toolWireService(t, test.version, test.result, form, `{"type":["object","null"]}`)
			_, err := service.Invoke(t.Context(), commandInvocation(t, "original-command", "write", input))
			testcheck.ErrorIs(t, err, frame.ErrOutcomeUnknown, "invalid response settled a command")
		}
	}
}

func TestToolResultRequiresOriginalContentArray(t *testing.T) {
	for _, result := range []string{"null", `{}`, `{"content":null}`, `{"content":{}}`, `{"Content":[]}`, `{"content":[],"isError":null}`, `{"content":[],"_meta":null}`} {
		t.Run(result, func(t *testing.T) {
			service := toolWireService(t, "2025-11-25", result, EnvelopeResult, `{"type":"object","required":["content"]}`)
			input, _ := framevalue.ParseJSON([]byte(`{}`))
			_, err := service.Invoke(t.Context(), commandInvocation(t, "original-command", "write", input))
			testcheck.ErrorIs(t, err, frame.ErrOutcomeUnknown, "invalid original result became success")
		})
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
		Name: method.Name(), InputSchema: method.Descriptor().Input, OutputSchema: method.Descriptor().Output,
		Annotations: &sdk.ToolAnnotations{ReadOnlyHint: true},
	}, func(context.Context, *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: "result"}}}, nil
	})
	service, err := connectCatalogOverPipe(t.Context(), t, server, method, 1, EnvelopeResult)
	testcheck.NoError(t, err)
	reply, err := service.Invoke(t.Context(), catalogInvocation(t, method))
	if err != nil {
		t.Fatalf("negotiated result was rejected: %s %v", reply.String(), err)
	}
}

func TestToolResultRetainsEnvelopeExtensions(t *testing.T) {
	const result = `{"content":[{"type":"text","text":"ok","vendor":{"exact":9007199254740993}}],"runId":"original-run","isError":false,"IsError":true,"ResultType":"input_required"}`
	service := toolWireService(t, "2025-11-25", result, EnvelopeResult, `{"type":"object","required":["content","runId"],"properties":{"content":{"type":"array"},"runId":{"type":"string"}}}`)
	input, _ := framevalue.ParseJSON([]byte(`{}`))
	reply, err := service.Invoke(t.Context(), commandInvocation(t, "original-command", "write", input))
	want, _ := framevalue.ParseJSON([]byte(result))
	if err != nil || reply != want {
		t.Fatalf("full result changed original fields: %s %v", reply.String(), err)
	}
}

func TestToolErrorRetainsOriginalEnvelope(t *testing.T) {
	const result = `{"content":[],"isError":true,"runId":"refused-run"}`
	service := toolWireService(t, "2025-11-25", result, StructuredResult, `{"type":"string"}`)
	input, _ := framevalue.ParseJSON([]byte(`{}`))
	_, err := service.Invoke(t.Context(), commandInvocation(t, "original-command", "write", input))
	reported, ok := errors.AsType[*ToolError](err)
	want, _ := framevalue.ParseJSON([]byte(result))
	if !ok || reported.Result != want {
		t.Fatalf("tool error lost original result: %v", err)
	}
}

func queryInvocation(t *testing.T, member string, input framevalue.JSON) frame.Invocation {
	t.Helper()
	invocation, err := frame.NewQueryInvocation(member, input)
	testcheck.NoError(t, err)
	return invocation
}

func commandInvocation(t *testing.T, id, member string, input framevalue.JSON) frame.Invocation {
	t.Helper()
	invocation, err := frame.NewCommandInvocation(id, member, input)
	testcheck.NoError(t, err)
	return invocation
}

func TestInputRequiredCannotReplayAnInvocation(t *testing.T) {
	for _, kind := range []frame.MethodKind{frame.Query, frame.Command} {
		t.Run(string(kind), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			method, err := frame.AdmitMethod(frame.MethodDescriptor{
				Name: "invoke", Kind: kind,
				Input: []byte(`{"type":"object","additionalProperties":false}`), Output: []byte(`{"type":"boolean"}`),
			})
			testcheck.NoError(t, err)
			var calls atomic.Int32
			server := sdk.NewServer(&sdk.Implementation{Name: "input-required-test", Version: "1"}, nil)
			server.AddTool(&sdk.Tool{Name: method.Name(), InputSchema: method.Descriptor().Input}, func(context.Context, *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
				if calls.Add(1) == 1 {
					return &sdk.CallToolResult{InputRequests: sdk.InputRequestMap{}, RequestState: "resume"}, nil
				}
				return &sdk.CallToolResult{StructuredContent: true}, nil
			})
			clientPipe, serverPipe := net.Pipe()
			serverSession, err := server.Connect(ctx, &sdk.IOTransport{Reader: serverPipe, Writer: serverPipe}, nil)
			testcheck.NoError(t, err)
			t.Cleanup(func() { _ = serverSession.Close() })
			service := connectedToolService(t, connectToolClient(ctx, t, clientPipe), StructuredResult, method)
			input, err := framevalue.ParseJSON([]byte(`{}`))
			testcheck.NoError(t, err)
			invocation := queryInvocation(t, method.Name(), input)
			if kind == frame.Command {
				invocation = commandInvocation(t, "original-command", method.Name(), input)
			}
			result, err := service.Invoke(ctx, invocation)
			if calls.Load() != 1 || result.Validate() == nil || !errors.Is(err, frame.ErrOutcomeUnknown) {
				t.Fatalf("input round changed dispatch policy: calls=%d, result=%s, error=%v", calls.Load(), result.String(), err)
			}
		})
	}
}

type fixtureSource struct{ program managed.Program }

func (s fixtureSource) Program(context.Context, framehost.UnitBinding) (managed.Program, error) {
	return s.program, nil
}

func checkExecution(t *testing.T, protocol transport.Protocol, capability frame.Capability, source func(*testing.T, string) managed.Program, want error, check func(context.Context, frame.Service, string)) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	dir, err := os.MkdirTemp("", "fm-")
	testcheck.NoError(t, err)
	defer os.RemoveAll(dir)
	supervisor, err := managed.OpenLocal(nil)
	testcheck.NoError(t, err)
	defer func() {
		testcheck.Check(t, supervisor.Close(context.Background()))
	}()
	admission := framehost.NewAdmission()
	store, err := sqlite.Open(ctx, sqlite.Config{Path: filepath.Join(dir, "state.db"), Admission: admission})
	testcheck.NoError(t, err)
	defer store.Close()
	host, err := framehost.New(ctx, framehost.Config{Authority: store})
	testcheck.NoError(t, err)
	defer func() {
		if outcome, err := host.Close(ctx); err != nil || !outcome.Released {
			t.Errorf("host close: %+v %v", outcome, err)
		}
	}()
	cfg := managed.Config{Supervisor: supervisor, Host: host, Source: fixtureSource{source(t, dir)}, CloseTimeout: 3 * time.Second, MaxFrameBytes: 1 << 20, Protocol: protocol}
	driver, err := managed.New(cfg)
	testcheck.NoError(t, err)
	testcheck.NoError(t, host.RegisterDriver(driver))
	contract, err := frame.NewPortableContract[frame.Service]("1", capability)
	testcheck.NoError(t, err)
	ref := contract.Ref()
	testcheck.NoError(t, host.Register(contract))
	unit := frame.UnitDeclaration{ID: "main", Profile: protocol.Profile(), Exports: []frame.ExportDeclaration{{Name: "service", Contract: ref}}}
	release, err := frame.Define(frame.Definition{Revision: framevalue.Hash([]byte("process integration fixture")), Units: []frame.Unit{{Declaration: unit}}})
	testcheck.NoError(t, err)
	_, err = host.Install(ctx, framehost.InstallationConfig{ID: "installed", Plugin: release, Configuration: []byte("{}"), Enabled: true})
	testcheck.NoError(t, err)
	export := frame.ExportRef{InstallationID: "installed", Release: release.Revision(), UnitID: "main", Export: "service", Contract: ref}
	plan, err := host.Plan(ctx, framehost.PlanRequest{Roots: []frame.ExportRef{export}})
	testcheck.NoError(t, err)
	owner := frame.NewLifetime(ctx)
	scope, err := host.Admission().OpenScope(ctx, "test")
	testcheck.NoError(t, err)
	use, err := host.Acquire(ctx, plan, framehost.UseConfig{Owner: owner, Scope: scope})
	testcheck.ErrorIs(t, err, want, "acquire")
	if err == nil {
		other := cfg
		other.Protocol = nil
		neutral, err := managed.New(other)
		testcheck.NoError(t, err)
		testcheck.ErrorIs(t, neutral.Recover(ctx), nil, "neutral recovery touched another profile's live attempt")
		testcheck.NoError(t, framehost.BorrowExport[frame.Service](ctx, use, export, func(ctx context.Context, svc frame.Service) error {
			check(ctx, svc, dir)
			return nil
		}))
		_, err = use.Close(ctx)
		testcheck.NoError(t, err)
		_, err = use.Close(ctx)
		testcheck.ErrorIs(t, err, nil, "repeat close")
	}
	_, err = owner.Close(ctx)
	testcheck.NoError(t, err)
	if outcome, err := host.Close(ctx); err != nil || !outcome.Released {
		t.Fatalf("retire host: %+v %v", outcome, err)
	}
	records, err := store.Attempts(ctx)
	if err != nil || len(records) != 1 || records[0].Attempt.Profile != protocol.Profile() || !records[0].ExitProven() {
		t.Fatalf("original attempt: %+v %v", records, err)
	}
	exit, err := supervisor.Observe(ctx, records[0].Attempt)
	if err != nil || exit.State != managed.ProcessExited || !reflect.DeepEqual(exit.Exit, records[0].Proof) {
		t.Fatalf("actual process exit: %+v %v", exit, err)
	}
}

const (
	promptFixture = "FRAME_MCP_PROMPTS_FIXTURE"
	promptTarget  = "welcome"
	promptMember  = "render"
	promptLarge   = "large-response"
)

func promptCapability(t *testing.T) frame.Capability {
	t.Helper()
	capability, err := frame.AdmitCapability(frame.CapabilityDescriptor{
		Protocol: frame.CapabilityProtocol, Reference: "author.welcome",
		Methods: []frame.MethodDescriptor{
			{
				Name: promptMember, Kind: frame.Query, Target: promptTarget,
				Input:  []byte(`{"type":"object","properties":{"name":{"type":"string"}},"required":["name"],"additionalProperties":false}`),
				Output: []byte(`{"type":"object","properties":{"messages":{"type":"array","minItems":1}},"required":["messages"]}`),
			},
		},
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
		return managed.Program{
			Command:          executable,
			ExecutableDigest: framevalue.Hash(program),
			Directory:        dir,
			Args:             []string{"-test.run=^TestPromptPeer$"},
			Env:              append(os.Environ(), promptFixture+"=1"),
		}
	}, nil, func(ctx context.Context, svc frame.Service, _ string) { verifyPrompt(ctx, t, svc) })
}

func verifyPrompt(ctx context.Context, t *testing.T, service frame.Service) {
	t.Helper()
	call := func(member, raw string) (framevalue.JSON, error) {
		data, err := framevalue.ParseJSON([]byte(raw))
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
	capability, err := frame.NewCapability("workspace.policy", read, drift)
	testcheck.NoError(t, err)
	checkExecution(t, TextResources(), capability, func(t *testing.T, dir string) managed.Program {
		executable, err := os.Executable()
		testcheck.NoError(t, err)
		program, err := os.ReadFile(executable)
		testcheck.NoError(t, err)
		return managed.Program{
			Command:          executable,
			ExecutableDigest: framevalue.Hash(program),
			Directory:        dir,
			Args:             []string{"-test.run=^TestTextResourcePeer$"},
			Env:              append(os.Environ(), resourceFixture+"=1"),
		}
	}, nil, func(ctx context.Context, svc frame.Service, _ string) {
		call := func(member string, raw string) (framevalue.JSON, error) {
			input, err := framevalue.ParseJSON([]byte(raw))
			if err != nil {
				return framevalue.JSON{}, err
			}
			invocation, err := frame.NewQueryInvocation(member, input)
			if err != nil {
				return framevalue.JSON{}, err
			}
			return svc.Invoke(ctx, invocation)
		}
		actual, err := call("policy", "{}")
		expected, _ := framevalue.EncodeJSON(retainedResourceText)
		if err != nil || actual != expected {
			t.Fatalf("approved mcp policy = %v, %v", actual, err)
		}
		_, err = call("policy", `{"uri":"policy://workspace/other"}`)
		testcheck.ErrorIs(t, err, frame.ErrContractMismatch, "the caller selected a different URI")
		_, err = call("drift", "{}")
		testcheck.ErrorIs(t, err, frame.ErrOutcomeUnknown, "a different resource was presented as the requested one")
	})
}
