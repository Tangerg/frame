package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Tangerg/frame"
	"github.com/Tangerg/frame/distribution"
	framehost "github.com/Tangerg/frame/host"
	"github.com/Tangerg/frame/value"
	"github.com/Tangerg/go-sdk/jsonrpc"
	sdk "github.com/Tangerg/go-sdk/mcp"
)

func TestApprovedPromptOverStreamableHTTPS(t *testing.T) {
	for _, jsonResponse := range []bool{true, false} {
		name := "sse"
		if jsonResponse {
			name = "json"
		}
		t.Run(name, func(t *testing.T) {
			const credential = "Bearer author-test"
			var authorized atomic.Int32
			server := welcomeServer()
			handler := sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return server }, &sdk.StreamableHTTPOptions{
				JSONResponse: jsonResponse,
			})
			httpServer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/mcp" || r.Header.Get("Authorization") != credential || r.Method == http.MethodGet {
					http.Error(w, "unexpected request", http.StatusForbidden)
					return
				}
				authorized.Add(1)
				handler.ServeHTTP(w, r)
			}))
			defer httpServer.Close()
			httpClient := *httpServer.Client()
			httpClient.Transport = authorizedTransport{httpClient.Transport, credential}
			const maximum = 4096
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			host, export, scope := installHTTP(t, ctx, Prompts(), promptCapability(t), httpServer.URL+"/mcp", &httpClient, maximum)
			if authorized.Load() != 0 {
				t.Fatal("install dialed an endpoint before Use admission")
			}
			plan, err := host.Plan(ctx, export)
			if err != nil {
				t.Fatal(err)
			}
			err = host.WithUse(ctx, scope, plan, func(use framehost.Use) error {
				return framehost.BorrowExport(ctx, use, export, func(ctx context.Context, service frame.Service) error {
					verifyPrompt(t, ctx, service)
					data, err := value.EncodeJSON(map[string]string{"name": promptLarge})
					if err != nil {
						return err
					}
					if _, err := service.Invoke(ctx, queryInvocation(t, promptMember, data)); !errors.Is(err, frame.ErrOutcomeUnknown) {
						t.Fatalf("oversize HTTP exchange: %v", err)
					}
					return nil
				})
			})
			if err != nil {
				t.Fatal(err)
			}
			if authorized.Load() == 0 {
				t.Fatal("no authenticated network request reached the server")
			}
			if report, err := host.Close(ctx); err != nil || !report.Released {
				t.Fatalf("original client release: %+v %v", report, err)
			}
		})
	}
}

func TestApprovedToolPreservesOriginalReplyAndCommandOverHTTPS(t *testing.T) {
	for _, response := range []struct {
		name string
		json bool
	}{{"json", true}, {"sse", false}} {
		t.Run(response.name, func(t *testing.T) {
			method, tool := catalogContract(t, frame.Command)
			capability, err := frame.NewCapability("remote.command", method.Descriptor())
			if err != nil {
				t.Fatal(err)
			}
			var calls, lists atomic.Int32
			identities := make(chan json.RawMessage, 2)
			server := sdk.NewServer(&sdk.Implementation{Name: "remote-command", Version: "1"}, nil)
			server.AddTool(tool, func(_ context.Context, request *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
				call := calls.Add(1)
				if call <= 2 {
					identities <- request.Params.Meta[commandIDMetadataKey]
				}
				if call == 1 {
					return &sdk.CallToolResult{StructuredContent: json.RawMessage(`{"accepted":true}`)}, nil
				}
				return nil, &jsonrpc.Error{Code: sdk.CodeHeaderMismatch, Message: "original header mismatch"}
			})
			server.AddReceivingMiddleware(func(next sdk.MethodHandler) sdk.MethodHandler {
				return func(ctx context.Context, name string, request sdk.Request) (sdk.Result, error) {
					if name == listToolsMethod {
						lists.Add(1)
					}
					return next(ctx, name, request)
				}
			})
			httpServer := httptest.NewTLSServer(sdk.NewStreamableHTTPHandler(
				func(*http.Request) *sdk.Server { return server }, &sdk.StreamableHTTPOptions{JSONResponse: response.json},
			))
			defer httpServer.Close()
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			host, export, scope := installHTTP(t, ctx, Tools(ToolConfig{MaxCatalogPages: 1}), capability, httpServer.URL, httpServer.Client(), 4096)
			plan, err := host.Plan(ctx, export)
			if err != nil {
				t.Fatal(err)
			}
			err = host.WithUse(ctx, scope, plan, func(use framehost.Use) error {
				return framehost.BorrowExport(ctx, use, export, func(ctx context.Context, service frame.Service) error {
					first := catalogInvocation(t, method)
					reply, err := service.Invoke(ctx, first)
					if err != nil || reply.String() != `{"accepted":true}` {
						t.Fatalf("approved tool result: %s, %v", reply, err)
					}
					second := commandInvocation(t, "second-command-原", method.Name(), first.Input())
					_, err = service.Invoke(ctx, second)
					var mismatch *jsonrpc.Error
					if !errors.Is(err, frame.ErrOutcomeUnknown) || !errors.As(err, &mismatch) || mismatch.Code != sdk.CodeHeaderMismatch {
						t.Fatalf("original uncertain call: %v", err)
					}
					for _, expected := range []string{first.CommandID(), second.CommandID()} {
						select {
						case raw := <-identities:
							var id string
							if err := json.Unmarshal(raw, &id); err != nil || id != expected {
								t.Fatalf("command identity: %q, %v", raw, err)
							}
						case <-ctx.Done():
							return ctx.Err()
						}
					}
					return nil
				})
			})
			if err != nil {
				t.Fatal(err)
			}
			if calls.Load() != 2 || lists.Load() != 1 {
				t.Fatalf("calls %d, catalog requests %d", calls.Load(), lists.Load())
			}
			if report, err := host.Close(ctx); err != nil || !report.Released {
				t.Fatalf("original client release: %+v %v", report, err)
			}
		})
	}
}

func TestExpiredHTTPSessionRetiresItsHostInstance(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	method, tool := catalogContract(t, frame.Query)
	capability, err := frame.NewCapability("remote.lookup", method.Descriptor())
	if err != nil {
		t.Fatal(err)
	}
	server := sdk.NewServer(&sdk.Implementation{Name: "stateful-peer", Version: "1"}, &sdk.ServerOptions{
		SupportedProtocolVersions: []string{"2025-11-25"},
	})
	server.AddTool(tool, func(context.Context, *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		return &sdk.CallToolResult{StructuredContent: json.RawMessage(`{"accepted":true}`)}, nil
	})
	endpoint := httptest.NewTLSServer(sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return server }, nil))
	defer endpoint.Close()
	host, export, scope := installHTTP(t, ctx, Tools(ToolConfig{MaxCatalogPages: 1}), capability, endpoint.URL, endpoint.Client(), 4096)
	plan, err := host.Plan(ctx, export)
	if err != nil {
		t.Fatal(err)
	}
	call := func() error {
		return host.WithUse(ctx, scope, plan, func(use framehost.Use) error {
			return framehost.BorrowExport(ctx, use, export, func(ctx context.Context, service frame.Service) error {
				_, err := service.Invoke(ctx, catalogInvocation(t, method))
				return err
			})
		})
	}
	if err := call(); err != nil {
		t.Fatal(err)
	}
	sessions := slices.Collect(server.Sessions())
	if len(sessions) != 1 {
		t.Fatalf("expected one stateful session, got %d", len(sessions))
	}
	if err := sessions[0].Close(); err != nil {
		t.Fatal(err)
	}
	if err := call(); !errors.Is(err, frame.ErrOutcomeUnknown) || !errors.Is(err, sdk.ErrSessionMissing) {
		t.Fatalf("call on expired session lost its original outcome: %v", err)
	}
	if err := host.WaitRetired(ctx, export.InstallationID); err != nil {
		t.Fatalf("expired SDK session remained published: %v", err)
	}
	if err := call(); err != nil {
		t.Fatalf("new use could not bind a fresh session: %v", err)
	}
}

func TestApprovedTextResourceOverHTTPS(t *testing.T) {
	method, err := frame.NewMethod[struct{}, string](frame.MethodConfig{Name: "policy", Kind: frame.Query, Target: approvedResource})
	if err != nil {
		t.Fatal(err)
	}
	capability, err := frame.NewCapability("workspace.policy", method.Descriptor())
	if err != nil {
		t.Fatal(err)
	}
	server := policyServer()
	httpServer := httptest.NewTLSServer(sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return server }, nil))
	defer httpServer.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	host, export, scope := installHTTP(t, ctx, TextResources(), capability, httpServer.URL, httpServer.Client(), 4096)
	plan, err := host.Plan(ctx, export)
	if err != nil {
		t.Fatal(err)
	}
	err = host.WithUse(ctx, scope, plan, func(use framehost.Use) error {
		return framehost.BorrowExport(ctx, use, export, func(ctx context.Context, service frame.Service) error {
			input, err := value.EncodeJSON(struct{}{})
			if err != nil {
				return err
			}
			reply, err := service.Invoke(ctx, queryInvocation(t, method.Name(), input))
			want, _ := value.EncodeJSON(retainedResourceText)
			if err != nil || reply != want {
				t.Fatalf("approved resource: %s, %v", reply, err)
			}
			return nil
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	if report, err := host.Close(ctx); err != nil || !report.Released {
		t.Fatalf("original client release: %+v %v", report, err)
	}
}

type authorizedTransport struct {
	delegate   http.RoundTripper
	credential string
}

func (t authorizedTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	request := r.Clone(r.Context())
	request.Header.Set("Authorization", t.credential)
	return t.delegate.RoundTrip(request)
}

func installHTTP(t *testing.T, ctx context.Context, protocol Protocol, capability *frame.Capability, endpoint string, client *http.Client, maxBytes int) (framehost.Host, framehost.ExportRef, framehost.ScopeGrant) {
	t.Helper()
	const unit, export, installation = "peer", "service", "source"
	contract, err := framehost.NewPortableContract[frame.Service]("1", capability)
	if err != nil {
		t.Fatal(err)
	}
	admission := framehost.NewAdmission()
	store, err := distribution.Open(distribution.Config{Directory: t.TempDir(), Admission: admission,
		Trust:    func(context.Context, distribution.Source, distribution.Release) error { return nil },
		Retained: func(context.Context, value.Digest) (bool, error) { return false, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	var imported value.Digest
	t.Cleanup(func() {
		if imported.Validate() == nil {
			if err := store.Remove(context.Background(), imported); err != nil {
				t.Error(err)
			}
		}
		if err := store.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	var archive bytes.Buffer
	_, err = distribution.Build(ctx, t.TempDir(), distribution.Manifest{Package: "mcp", Version: "1",
		Contracts: []framehost.ContractRef{contract.Ref()},
		Units: []distribution.Unit{{ID: unit, Profile: protocol.HTTPProfile(),
			Exports: []distribution.Export{{ExportDeclaration: framehost.ExportDeclaration{Name: export, Contract: contract.Ref()}}}}},
	}, &archive)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "mcp.zip")
	if err := os.WriteFile(path, archive.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	lease, err := store.ImportArchive(ctx, path, new(value.Hash(archive.Bytes())), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Close()
	imported = lease.Snapshot().Digest
	ref := framehost.UnitRef{ReleaseRef: framehost.ReleaseRef{InstallationID: installation, Release: imported}, UnitID: unit}
	driver, err := NewHTTP(HTTPConfig{Protocol: protocol, MaxFrameBytes: maxBytes, PrepareTimeout: 3 * time.Second,
		Targets: []HTTPTarget{{Unit: ref, Endpoint: endpoint, Client: client}},
	})
	if err != nil {
		t.Fatal(err)
	}
	host, err := framehost.New(ctx, framehost.Config{Authority: admission, Drivers: []framehost.Driver{driver}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = host.Close(context.Background()) })
	if err := host.Register(contract); err != nil {
		t.Fatal(err)
	}
	if _, err := lease.Install(ctx, host, distribution.Installation{ID: "other", Enabled: true}); !errors.Is(err, framehost.ErrUnavailable) {
		t.Fatalf("unapproved archive target accepted: %v", err)
	}
	if _, err := lease.Install(ctx, host, distribution.Installation{ID: installation, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	scope, err := admission.OpenScope(ctx, "author")
	if err != nil {
		t.Fatal(err)
	}
	return host, ref.Export(export, contract.Ref()), scope
}
