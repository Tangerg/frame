package mcp

import (
	"bytes"
	"context"
	jsonv1 "encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/runtime/distribution"
	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/runtime/managed"
	"github.com/Tangerg/frame/runtime/sqlite"
	"github.com/Tangerg/frame/runtime/transport"
	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
	"github.com/Tangerg/go-sdk/jsonrpc"
	sdk "github.com/Tangerg/go-sdk/mcp"
)

type catalogExport struct {
	name       string
	capability frame.Capability
}

func prepareCatalog(t *testing.T, ctx context.Context, exports []catalogExport, check func(context.Context, framehost.Setup) error) error {
	t.Helper()
	host, err := framehost.New(ctx, framehost.Config{})
	testcheck.NoError(t, err)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if outcome, err := host.Close(ctx); err != nil || !outcome.Released {
			t.Errorf("catalog host cleanup: %+v %v", outcome, err)
		}
	})
	var declarations []frame.ExportDeclaration
	for _, export := range exports {
		contract, err := frame.NewPortableContract[frame.Service]("1", export.capability)
		testcheck.NoError(t, err)
		testcheck.NoError(t, host.Register(contract))
		declarations = append(declarations, frame.ExportDeclaration{Name: export.name, Contract: contract.Ref()})
	}
	prepared := errors.New("catalog preparation observed")
	plugin, err := frame.Define(frame.Definition{
		Revision: framevalue.Hash([]byte("catalog-admission")),
		Units: []frame.Unit{{
			Declaration: frame.UnitDeclaration{ID: "main", Profile: frame.NativeGo, Exports: declarations},
			Setup: func(ctx context.Context, setup frame.Setup) ([]frame.ExportValue, error) {
				if err := check(ctx, setup.(framehost.Setup)); err != nil {
					return nil, err
				}
				return nil, prepared
			},
		}},
	})
	testcheck.NoError(t, err)
	_, err = host.Install(ctx, framehost.InstallationConfig{ID: "catalog", Plugin: plugin, Enabled: true})
	testcheck.NoError(t, err)
	root := frame.ExportRef{InstallationID: "catalog", Release: plugin.Revision(), UnitID: "main", Export: declarations[0].Name, Contract: declarations[0].Contract}
	plan, err := host.Plan(ctx, framehost.PlanRequest{Roots: []frame.ExportRef{root}})
	testcheck.NoError(t, err)
	_, err = host.Activate(ctx, plan)
	if errors.Is(err, prepared) {
		return nil
	}
	return err
}

func connectPreparedCatalog(t *testing.T, ctx context.Context, connection transport.Connection, server *sdk.Server) ([]frame.ExportValue, error) {
	t.Helper()
	clientPipe, serverPipe := net.Pipe()
	t.Cleanup(func() { _ = clientPipe.Close(); _ = serverPipe.Close() })
	serverSession, err := server.Connect(ctx, &sdk.IOTransport{Reader: serverPipe, Writer: serverPipe}, nil)
	testcheck.NoError(t, err)
	t.Cleanup(func() { _ = serverSession.Close() })
	t.Cleanup(func() { _ = connection.Close(context.Background()) })
	return connection.Connect(ctx, clientPipe)
}

func TestToolsPrepareRequiresImplicitToolTarget(t *testing.T) {
	for _, target := range []string{"lookup", "another-tool"} {
		t.Run(target, func(t *testing.T) {
			capability, err := frame.AdmitCapability(frame.CapabilityDescriptor{
				Protocol: frame.CapabilityProtocol, Reference: "catalog.search",
				Methods: []frame.MethodDescriptor{
					{
						Name: "lookup", Kind: frame.Query, Target: target,
						Input: []byte(inputSchema), Output: []byte(outputSchema),
					},
				},
			})
			testcheck.NoError(t, err)
			err = prepareCatalog(t, t.Context(), []catalogExport{{"search", capability}}, func(_ context.Context, setup framehost.Setup) error {
				_, err := Tools(ToolConfig{MaxCatalogPages: 1}).Prepare(setup, nil, 1<<20)
				return err
			})
			if !errors.Is(err, frame.ErrContractMismatch) {
				t.Fatalf("tool target %q passed preparation: %v", target, err)
			}
		})
	}
}

func TestConnectRequiresTheMatchingServerCapability(t *testing.T) {
	declare := func(method frame.Method, err error) frame.Capability {
		testcheck.NoError(t, err)
		capability, err := frame.NewCapability("catalog.search", method)
		testcheck.NoError(t, err)
		return capability
	}
	for _, test := range []struct {
		name       string
		protocol   Protocol
		capability frame.Capability
	}{
		{"tools", Tools(ToolConfig{MaxCatalogPages: 1}), declare(frame.NewMethod[struct{}, struct{}](frame.MethodConfig{Name: "lookup", Kind: frame.Query}))},
		{"prompts", Prompts(), promptCapability(t)},
		{"text-resources", TextResources(), declare(frame.NewMethod[struct{}, string](frame.MethodConfig{Name: "policy", Kind: frame.Query, Target: approvedResource}))},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			err := prepareCatalog(t, ctx, []catalogExport{{"search", test.capability}}, func(ctx context.Context, setup framehost.Setup) error {
				connection, err := test.protocol.Prepare(setup, nil, 1<<20)
				if err != nil {
					t.Errorf("prepare: %v", err)
					return err
				}
				_, err = connectPreparedCatalog(t, ctx, connection, sdk.NewServer(&sdk.Implementation{Name: "empty", Version: "1"}, nil))
				return err
			})
			if !errors.Is(err, frame.ErrContractMismatch) || !strings.Contains(err.Error(), "offers no "+test.name) {
				t.Fatalf("a server without %s: %v", test.name, err)
			}
		})
	}
}

func TestToolsPrepareRejectsContradictorySharedSchemas(t *testing.T) {
	for _, conflict := range []string{"input", "output"} {
		t.Run(conflict, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			var exports []catalogExport
			for index, name := range []string{"first", "second"} {
				member := frame.MethodDescriptor{Name: "write", Kind: frame.Command, Input: []byte(inputSchema), Output: []byte(outputSchema)}
				if index == 1 {
					if conflict == "input" {
						member.Input = []byte(`{"type":"object","properties":{"action":{"type":"integer"}},"additionalProperties":false}`)
					} else {
						member.Output = []byte(`{"type":"boolean"}`)
					}
				}
				capability, err := frame.AdmitCapability(frame.CapabilityDescriptor{Protocol: frame.CapabilityProtocol, Reference: "catalog." + name, Methods: []frame.MethodDescriptor{member}})
				testcheck.NoError(t, err)
				exports = append(exports, catalogExport{name, capability})
			}
			err := prepareCatalog(t, ctx, exports, func(_ context.Context, setup framehost.Setup) error {
				connection, err := Tools(ToolConfig{MaxCatalogPages: 1}).Prepare(setup, nil, 1<<20)
				if connection != nil {
					_ = connection.Close(context.Background())
				}
				return err
			})
			testcheck.ErrorIs(t, err, frame.ErrContractMismatch, "contradictory catalog crossed prepare")
			for _, evidence := range []string{"write", "first", "second", conflict} {
				if !strings.Contains(err.Error(), evidence) {
					t.Fatalf("conflict diagnostic lost %q: %v", evidence, err)
				}
			}
		})
	}
}

func TestToolsPrepareRetainsSharedViewsAndRemoteRequirements(t *testing.T) {
	for _, envelopeFirst := range []bool{false, true} {
		for _, readOnly := range []bool{false, true} {
			t.Run(fmt.Sprintf("envelope-first=%t/read-only=%t", envelopeFirst, readOnly), func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
				defer cancel()
				var exports []catalogExport
				for _, name := range []string{"structured", "envelope"} {
					member := frame.MethodDescriptor{Name: "read", Kind: frame.Query, Input: []byte(inputSchema), Output: []byte(outputSchema)}
					if name == "envelope" {
						member.Kind = frame.Command
						member.Input = []byte(`{"properties":{"action":{"type":"string"}},"additionalProperties":false,"type":"object"}`)
						member.Output = []byte(`{"type":"object","required":["content"],"properties":{"content":{"type":"array"}}}`)
					}
					capability, err := frame.AdmitCapability(frame.CapabilityDescriptor{Protocol: frame.CapabilityProtocol, Reference: "catalog." + name, Methods: []frame.MethodDescriptor{member}})
					testcheck.NoError(t, err)
					exports = append(exports, catalogExport{name, capability})
				}
				if envelopeFirst {
					slices.Reverse(exports)
				}
				protocol := Tools(ToolConfig{MaxCatalogPages: 1, Result: func(export frame.ExportDeclaration, _ string) ToolResult {
					return resultWhen(export.Name == "envelope")
				}})
				err := prepareCatalog(t, ctx, exports, func(ctx context.Context, setup framehost.Setup) error {
					connection, err := protocol.Prepare(setup, nil, 1<<20)
					if err != nil {
						return err
					}
					server := sdk.NewServer(&sdk.Implementation{Name: "shared-tools", Version: "1"}, nil)
					server.AddTool(&sdk.Tool{Name: "read", InputSchema: jsonv1.RawMessage(inputSchema), OutputSchema: jsonv1.RawMessage(outputSchema), Annotations: &sdk.ToolAnnotations{ReadOnlyHint: readOnly}},
						func(context.Context, *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
							return &sdk.CallToolResult{StructuredContent: jsonv1.RawMessage(`{"n":1}`), Content: []sdk.Content{&sdk.TextContent{Text: "shared result"}}}, nil
						})
					values, err := connectPreparedCatalog(t, ctx, connection, server)
					if err != nil {
						return err
					}
					input, err := framevalue.ParseJSON([]byte(`{}`))
					if err != nil {
						return err
					}
					for _, exported := range values {
						invocation := queryInvocation(t, "read", input)
						if exported.Name == "envelope" {
							invocation = commandInvocation(t, "original-command", "read", input)
						}
						output, err := exported.Value.(frame.Service).Invoke(ctx, invocation)
						if err != nil {
							return err
						}
						if exported.Name == "structured" && output.String() != `{"n":1}` || exported.Name == "envelope" && !strings.Contains(output.String(), "shared result") {
							return fmt.Errorf("shared view %s changed its output: %s", exported.Name, output)
						}
					}
					return nil
				})
				if readOnly && err != nil || !readOnly && !errors.Is(err, frame.ErrContractMismatch) {
					t.Fatalf("shared catalog or remote read-only requirement changed: %v", err)
				}
			})
		}
	}
}

func catalogContract(t *testing.T, kind frame.MethodKind) (frame.Method, *sdk.Tool) {
	t.Helper()
	method, err := frame.AdmitMethod(frame.MethodDescriptor{
		Name: "invoke", Kind: kind,
		Input:  []byte(`{"type":"object","additionalProperties":false}`),
		Output: []byte(`{"type":"object","required":["accepted"],"properties":{"accepted":{"type":"boolean"}},"additionalProperties":false}`),
	})
	testcheck.NoError(t, err)
	tool := &sdk.Tool{
		Name: method.Name(), InputSchema: method.Descriptor().Input,
		OutputSchema: method.Descriptor().Output,
		Annotations:  &sdk.ToolAnnotations{ReadOnlyHint: kind == frame.Query},
	}
	return method, tool
}

func connectCatalogOverPipe(t *testing.T, ctx context.Context, server *sdk.Server, method frame.Method, pages int, form ToolResult) (frame.Service, error) {
	t.Helper()
	clientPipe, serverPipe := net.Pipe()
	t.Cleanup(func() { _ = clientPipe.Close(); _ = serverPipe.Close() })
	serverSession, err := server.Connect(ctx, &sdk.IOTransport{Reader: serverPipe, Writer: serverPipe}, nil)
	testcheck.NoError(t, err)
	t.Cleanup(func() { _ = serverSession.Close() })
	required := make(toolRequirements)
	testcheck.NoError(t, required.admit("service", method, form))
	catalog := toolCatalog{pages: pages, required: required}
	connection := &sessionBinding{maximum: 1 << 20, admit: catalog.admit}
	t.Cleanup(func() { _ = connection.Close(ctx) })
	_, err = connection.Connect(ctx, clientPipe)
	if err != nil {
		return frame.Service{}, err
	}
	t.Logf("negotiated MCP protocol=%s", connection.session.InitializeResult().ProtocolVersion)
	return connectedToolService(t, connection, form, method), nil
}

func catalogInvocation(t *testing.T, method frame.Method) frame.Invocation {
	t.Helper()
	input, err := framevalue.ParseJSON([]byte(`{}`))
	testcheck.NoError(t, err)
	var invocation frame.Invocation
	if method.Kind() == frame.Command {
		invocation, err = frame.NewCommandInvocation("original-command", method.Name(), input)
	} else {
		invocation, err = frame.NewQueryInvocation(method.Name(), input)
	}
	testcheck.NoError(t, err)
	return invocation
}

func TestToolsRejectImplicitCatalogRefreshAfterBinding(t *testing.T) {
	for _, kind := range []frame.MethodKind{frame.Query, frame.Command} {
		t.Run(string(kind), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			method, tool := catalogContract(t, kind)
			var calls, refreshPages atomic.Int32
			server := sdk.NewServer(&sdk.Implementation{Name: "catalog-refresh", Version: "1"}, nil)
			server.AddTool(tool, func(context.Context, *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
				calls.Add(1)
				return nil, &jsonrpc.Error{Code: sdk.CodeHeaderMismatch, Message: "original header mismatch"}
			})
			server.AddReceivingMiddleware(func(next sdk.MethodHandler) sdk.MethodHandler {
				return func(ctx context.Context, name string, request sdk.Request) (sdk.Result, error) {
					if name == listToolsMethod && calls.Load() != 0 {
						page := refreshPages.Add(1)
						if page <= 3 {
							return &sdk.ListToolsResult{NextCursor: fmt.Sprint(page)}, nil
						}
						changed := *tool
						changed.InputSchema = jsonv1.RawMessage(`{"type":"object","properties":{"region":{"type":"string","x-mcp-header":"Region"}}}`)
						return &sdk.ListToolsResult{Tools: []*sdk.Tool{&changed}}, nil
					}
					return next(ctx, name, request)
				}
			})
			service, err := connectCatalogOverPipe(t, ctx, server, method, 1, StructuredResult)
			testcheck.NoError(t, err)
			_, err = service.Invoke(ctx, catalogInvocation(t, method))
			var mismatch *jsonrpc.Error
			if !errors.Is(err, frame.ErrOutcomeUnknown) || !errors.As(err, &mismatch) || mismatch.Code != sdk.CodeHeaderMismatch {
				t.Fatalf("original uncertain MCP failure was replaced: %v", err)
			}
			if pages, invocations := refreshPages.Load(), calls.Load(); pages != 0 || invocations != 1 {
				t.Fatalf("frozen binding reopened discovery or replayed invocation: refreshPages=%d calls=%d", pages, invocations)
			}
		})
	}
}

func TestToolsDiscoveryStillHonorsCatalogBudget(t *testing.T) {
	for _, kind := range []frame.MethodKind{frame.Query, frame.Command} {
		for _, test := range []struct {
			name        string
			budget      int
			emptyPages  int
			repeat      bool
			servedPages int32
			want        error
		}{
			{name: "exact-budget", budget: 3, emptyPages: 2, servedPages: 3},
			{name: "empty-pages-exceed-budget", budget: 2, emptyPages: 2, servedPages: 2, want: frame.ErrCapacity},
			{name: "repeated-cursor", budget: 3, emptyPages: 2, repeat: true, servedPages: 2, want: frame.ErrContractMismatch},
		} {
			t.Run(string(kind)+"/"+test.name, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
				defer cancel()
				method, tool := catalogContract(t, kind)
				var pages, calls atomic.Int32
				server := sdk.NewServer(&sdk.Implementation{Name: "bounded-catalog", Version: "1"}, nil)
				server.AddTool(tool, func(context.Context, *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
					calls.Add(1)
					return &sdk.CallToolResult{StructuredContent: jsonv1.RawMessage(`{"accepted":true}`)}, nil
				})
				server.AddReceivingMiddleware(func(next sdk.MethodHandler) sdk.MethodHandler {
					return func(ctx context.Context, name string, request sdk.Request) (sdk.Result, error) {
						if name == listToolsMethod {
							page := pages.Add(1)
							if page <= int32(test.emptyPages) {
								cursor := fmt.Sprint(page)
								if test.repeat {
									cursor = "repeated-cursor"
								}
								return &sdk.ListToolsResult{NextCursor: cursor}, nil
							}
							return &sdk.ListToolsResult{Tools: []*sdk.Tool{tool}}, nil
						}
						return next(ctx, name, request)
					}
				})
				service, err := connectCatalogOverPipe(t, ctx, server, method, test.budget, StructuredResult)
				if !errors.Is(err, test.want) || pages.Load() != test.servedPages {
					t.Fatalf("catalog admission: pages=%d error=%v; want pages=%d error=%v", pages.Load(), err, test.servedPages, test.want)
				}
				if test.want != nil {
					testcheck.Equal(t, calls.Load(), 0, "refused catalog dispatched a tool")
					return
				}
				result, err := service.Invoke(ctx, catalogInvocation(t, method))
				if err != nil || result.String() != `{"accepted":true}` || calls.Load() != 1 || pages.Load() != test.servedPages {
					t.Fatalf("admitted tool: result=%s error=%v calls=%d pages=%d", result, err, calls.Load(), pages.Load())
				}
			})
		}
	}
}

func TestInstallToolArchive(t *testing.T) {
	ctx := t.Context()
	gate := framehost.NewAdmission()
	state, err := sqlite.Open(ctx, sqlite.Config{Path: filepath.Join(t.TempDir(), "state.db"), Admission: gate})
	testcheck.NoError(t, err)
	defer state.Close()
	client, err := managed.DialSupervisor(filepath.Join(t.TempDir(), "unused"))
	testcheck.NoError(t, err)
	host, err := framehost.New(ctx, framehost.Config{Authority: state})
	testcheck.NoError(t, err)
	defer host.Close(ctx)
	driver, err := managed.New(managed.Config{Supervisor: client, Host: host, Source: fixtureSource{}, CloseTimeout: time.Second, MaxFrameBytes: 1024, Protocol: Tools(ToolConfig{MaxCatalogPages: 1})})
	testcheck.NoError(t, err)
	store, err := distribution.Open(distribution.Config{Directory: t.TempDir(), Admission: gate, Trust: func(context.Context, distribution.Source, distribution.Release) error { return nil }, Retained: func(context.Context, framevalue.Digest) (bool, error) { return false, nil }})
	testcheck.NoError(t, err)
	defer store.Close(ctx)
	root := t.TempDir()
	testcheck.NoError(t, os.WriteFile(filepath.Join(root, "backend"), []byte("fixture"), 0o700))
	variant := distribution.Variant{OS: runtime.GOOS, Arch: runtime.GOARCH, Path: "backend"}
	for i, tc := range []struct {
		name     string
		variants []distribution.Variant
		want     error
	}{
		{"missing-entry", nil, frame.ErrInvalid},
		{"registered", []distribution.Variant{variant}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var archive bytes.Buffer
			manifest := distribution.Manifest{Package: "tools", Version: "1", Artifacts: []distribution.Artifact{{Path: "backend", Executable: true}}, Units: []distribution.Unit{{ID: "tools", Profile: driver.Profile(), Variants: tc.variants}}}
			_, err := distribution.Build(ctx, root, manifest, &archive)
			testcheck.NoError(t, err)
			path := filepath.Join(t.TempDir(), "plugin.zip")
			testcheck.NoError(t, os.WriteFile(path, archive.Bytes(), 0o600))
			digest := framevalue.Hash(archive.Bytes())
			lease, err := store.ImportArchive(ctx, path, new(digest), nil)
			testcheck.NoError(t, err)
			defer func() {
				testcheck.Check(t, errors.Join(lease.Close(), store.Remove(ctx, lease.Snapshot().Digest)))
			}()
			config := distribution.Installation{ID: "tools", Enabled: true}
			if i == 0 {
				_, err := lease.Install(ctx, host, config)
				testcheck.ErrorIs(t, err, framehost.ErrUnavailable, "unregistered driver")
				testcheck.NoError(t, host.RegisterDriver(driver))
			}
			if _, err := lease.Install(ctx, host, config); !errors.Is(err, tc.want) {
				t.Fatalf("install: %v, want %v", err, tc.want)
			}
		})
	}
}
