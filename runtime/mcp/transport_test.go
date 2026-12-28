package mcp

import (
	"bufio"
	"bytes"
	"context"
	jsonv1 "encoding/json"
	"encoding/json/jsontext"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"time"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/runtime/distribution"
	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
	"github.com/Tangerg/go-sdk/jsonrpc"
	sdk "github.com/Tangerg/go-sdk/mcp"
)

type inputStream struct{ io.Reader }

func (inputStream) Write(data []byte) (int, error) { return len(data), nil }
func (inputStream) Close() error                   { return nil }

func mustTransport(t *testing.T, channel io.ReadWriteCloser, maximum int) *Transport {
	t.Helper()
	transport, err := NewTransport(channel, maximum)
	testcheck.NoError(t, err)
	return transport
}

func connectToolClient(ctx context.Context, t *testing.T, channel io.ReadWriteCloser) *sessionBinding {
	t.Helper()
	c := &sessionBinding{maximum: 1 << 20, admit: func(context.Context, *sdk.Client, *sdk.ClientSession) error { return nil }}
	_, err := c.Connect(ctx, channel)
	testcheck.NoError(t, err)
	t.Cleanup(func() { _ = c.Close(context.Background()) })
	return c
}

func TestTransportRequiresAnAttachedStreamAndFrameBudget(t *testing.T) {
	from, to := net.Pipe()
	defer from.Close()
	defer to.Close()
	for _, test := range []struct {
		name    string
		channel io.ReadWriteCloser
		maximum int
	}{
		{name: "zero budget", channel: from},
		{name: "negative budget", channel: from, maximum: -1},
		{name: "missing stream", maximum: 256},
		{name: "nil stream pointer", channel: (*net.TCPConn)(nil), maximum: 256},
	} {
		if transport, err := NewTransport(test.channel, test.maximum); !errors.Is(err, frame.ErrInvalid) || transport != nil {
			t.Fatalf("%s: got %v, %v", test.name, transport, err)
		}
	}
	var missing Transport
	_, err := missing.Connect(t.Context())
	testcheck.ErrorIs(t, err, frame.ErrInvalid, "unissued transport")
}

func TestFailedInitializationConsumesThePreparedBinding(t *testing.T) {
	binding := &sessionBinding{maximum: 4096}
	_, err := binding.Connect(t.Context(), inputStream{strings.NewReader("")})
	testcheck.Error(t, err, "a disconnected server initialized a session")
	testcheck.NoError(t, binding.Close(t.Context()))
	_, err = binding.Connect(t.Context(), inputStream{strings.NewReader("")})
	testcheck.ErrorIs(t, err, frame.ErrClosed, "second initialization of the same binding")
}

func TestTransportTransfersItsAttachedStreamOnce(t *testing.T) {
	attached, other := net.Pipe()
	defer other.Close()
	transport := mustTransport(t, attached, 256)
	original, err := transport.Connect(t.Context())
	testcheck.NoError(t, err)
	defer original.Close()
	if duplicate, err := transport.Connect(t.Context()); !errors.Is(err, frame.ErrClosed) || duplicate != nil {
		if duplicate != nil {
			defer duplicate.Close()
		}
		t.Fatalf("a second connection added another SDK reader to the original stream: %v", err)
	}
	written := make(chan error, 1)
	go func() {
		_, err := io.WriteString(other, `{"jsonrpc":"2.0","id":1,"method":"ping"}`+"\n")
		written <- err
	}()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	_, err = original.Read(ctx)
	testcheck.ErrorIs(t, err, nil, "the original SDK reader lost its attachment")
	testcheck.NoError(t, <-written)
	testcheck.NoError(t, original.Close())
	_, err = transport.Connect(t.Context())
	testcheck.ErrorIs(t, err, frame.ErrClosed, "closed session's stream was offered again")
}

func TestCanceledConnectLeavesItsUnclaimedAttachment(t *testing.T) {
	attached, other := net.Pipe()
	defer attached.Close()
	defer other.Close()
	transport := mustTransport(t, attached, 256)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if session, err := transport.Connect(ctx); !errors.Is(err, context.Canceled) || session != nil {
		if session != nil {
			defer session.Close()
		}
		t.Fatalf("canceled connect claimed the original stream: %v", err)
	}
	session, err := transport.Connect(t.Context())
	testcheck.NoError(t, err)
	defer session.Close()
}

func TestInboundFrameBudgetIsIndependentOfEarlierFramesAndReadBoundaries(t *testing.T) {
	const maximum = 256
	small := `{"jsonrpc":"2.0","id":1,"method":"ping"}` + "\n"
	message := func(size int) string {
		prefix := `{"jsonrpc":"2.0","id":2,"method":"ping","params":{"value":"`
		suffix := `"}}` + "\n"
		return prefix + strings.Repeat("x", size-len(prefix)-len(suffix)) + suffix
	}
	for _, test := range []struct {
		name     string
		input    string
		accepted int
		failure  error
	}{
		{name: "exact budget", input: message(maximum), accepted: 1, failure: io.EOF},
		{name: "consecutive exact budgets", input: message(maximum) + message(maximum), accepted: 2, failure: io.EOF},
		{name: "call batch", input: `[{"jsonrpc":"2.0","id":1,"method":"ping"},{"jsonrpc":"2.0","id":2,"method":"ping"}]` + "\n", failure: frame.ErrContractMismatch},
		{name: "null", input: "null\n", failure: frame.ErrContractMismatch},
		{name: "oversized alone", input: message(maximum + 1), failure: frame.ErrCapacity},
		{name: "small then oversized", input: small + message(maximum+21), accepted: 1, failure: frame.ErrCapacity},
		{name: "oversized whitespace suffix", input: strings.TrimSuffix(small, "\n") + strings.Repeat(" ", maximum) + "\n", failure: frame.ErrCapacity},
		{name: "unterminated frame", input: strings.TrimSuffix(small, "\n"), failure: io.ErrUnexpectedEOF},
		{name: "oversized unterminated frame", input: strings.TrimSuffix(message(maximum+2), "\n"), failure: frame.ErrCapacity},
		{name: "multiline value", input: "{\n" + strings.TrimPrefix(small, "{"), failure: frame.ErrContractMismatch},
		{name: "multiline whitespace cannot extend a value", input: "{\n" + strings.Repeat(" \n", maximum) + strings.TrimPrefix(small, "{"), failure: frame.ErrContractMismatch},
		{name: "blank frames cannot aggregate", input: strings.Repeat(" \n", maximum) + small, failure: frame.ErrContractMismatch},
		{name: "one line cannot contain multiple values", input: "{}{}\n", failure: frame.ErrContractMismatch},
		{name: "invalid UTF-8", input: "{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"\xff\"}\n", failure: frame.ErrContractMismatch},
		{name: "duplicate message identity", input: `{"jsonrpc":"2.0","id":1,"id":2,"method":"ping"}` + "\n", failure: frame.ErrContractMismatch},
	} {
		t.Run(test.name, func(t *testing.T) {
			for _, chunks := range []struct {
				name string
				read func(io.Reader) io.Reader
			}{
				{name: "together", read: func(r io.Reader) io.Reader { return r }},
				{name: "one byte", read: iotest.OneByteReader},
				{name: "short reads", read: iotest.HalfReader},
			} {
				t.Run(chunks.name, func(t *testing.T) {
					channel := inputStream{chunks.read(strings.NewReader(test.input))}
					connection, err := mustTransport(t, channel, maximum).Connect(t.Context())
					testcheck.NoError(t, err)
					defer connection.Close()
					for index := range test.accepted {
						if _, err := connection.Read(t.Context()); err != nil {
							t.Fatalf("accepted frame %d: %v", index, err)
						}
					}
					if _, err := connection.Read(t.Context()); !errors.Is(err, test.failure) {
						t.Fatalf("frame admission: got %v, want %v", err, test.failure)
					}
				})
			}
		})
	}
}

func TestUnterminatedInboundFrameFailsAtBudgetWithoutWaitingForEOF(t *testing.T) {
	const maximum = 256
	from, to := net.Pipe()
	defer to.Close()
	connection, err := mustTransport(t, from, maximum).Connect(t.Context())
	testcheck.NoError(t, err)
	defer connection.Close()
	written := make(chan error, 1)
	go func() { _, err := io.WriteString(to, strings.Repeat(" ", maximum)); written <- err }()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	_, err = connection.Read(ctx)
	testcheck.ErrorIs(t, err, frame.ErrCapacity, "unterminated frame admission")
	testcheck.NoError(t, <-written)
}

type blockedWriter struct {
	net.Conn
	entered chan struct{}
}

func (w blockedWriter) Write(p []byte) (int, error) {
	close(w.entered)
	return w.Conn.Write(p)
}

func TestCanceledBlockedWriteReleasesStream(t *testing.T) {
	from, to := net.Pipe()
	defer to.Close()
	writer := blockedWriter{from, make(chan struct{})}
	transport := mustTransport(t, writer, 1<<10)
	conn, err := transport.Connect(t.Context())
	testcheck.NoError(t, err)
	defer conn.Close()
	message, err := jsonrpc.DecodeMessage([]byte(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
	testcheck.NoError(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- conn.Write(ctx, message) }()
	select {
	case <-writer.entered:
	case <-time.After(time.Second):
		t.Fatal("write never began")
	}
	cancel()
	select {
	case err := <-done:
		testcheck.ErrorIs(t, err, io.ErrClosedPipe, "blocked write")
	case <-time.After(time.Second):
		t.Fatal("canceled write remains blocked")
	}
}

type queuedContext struct {
	context.Context
	observe func()
}

func (q queuedContext) Done() <-chan struct{} {
	q.observe()
	return q.Context.Done()
}

func TestCancelQueuedWriteKeepsActiveSenderAndReader(t *testing.T) {
	from, to := net.Pipe()
	defer to.Close()
	writer := blockedWriter{from, make(chan struct{})}
	conn, err := mustTransport(t, writer, 1<<10).Connect(t.Context())
	testcheck.NoError(t, err)
	defer conn.Close()
	message, err := jsonrpc.DecodeMessage([]byte(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
	testcheck.NoError(t, err)
	first := make(chan error, 1)
	go func() { first <- conn.Write(t.Context(), message) }()
	select {
	case <-writer.entered:
	case <-time.After(time.Second):
		t.Fatal("first write never began")
	}
	base, cancel := context.WithCancel(t.Context())
	defer cancel()
	queued := make(chan struct{})
	ctx := queuedContext{base, sync.OnceFunc(func() { close(queued) })}
	second := make(chan error, 1)
	go func() { second <- conn.Write(ctx, message) }()
	select {
	case <-queued:
	case <-time.After(time.Second):
		t.Fatal("second writer never entered queue")
	}
	cancel()
	select {
	case err := <-second:
		testcheck.ErrorIs(t, err, context.Canceled, "queued write")
	case <-time.After(time.Second):
		t.Fatal("queued cancellation waited for the active writer")
	}
	testcheck.NoError(t, to.SetDeadline(time.Now().Add(time.Second)))
	_, err = bufio.NewReader(to).ReadBytes('\n')
	testcheck.ErrorIs(t, err, nil, "active frame lost")
	testcheck.ErrorIs(t, <-first, nil, "active write")
	read := make(chan error, 1)
	go func() { _, err := conn.Read(t.Context()); read <- err }()
	_, err = io.WriteString(to, `{"jsonrpc":"2.0","id":1,"result":{}}`+"\n")
	testcheck.ErrorIs(t, err, nil, "response stream closed")
	testcheck.ErrorIs(t, <-read, nil, "other call lost its response")
}

func TestCustomProtocolClientConnectsThroughTransport(t *testing.T) {
	ctx := t.Context()
	server := sdk.NewServer(&sdk.Implementation{Name: "custom", Version: "1"}, nil)
	server.AddTool(&sdk.Tool{Name: "echo", InputSchema: jsonv1.RawMessage(`{"type":"object"}`)}, func(context.Context, *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: strings.Repeat("x", 1<<10)}}}, nil
	})
	clientPipe, serverPipe := net.Pipe()
	serverSession, err := server.Connect(ctx, &sdk.IOTransport{Reader: serverPipe, Writer: serverPipe}, nil)
	testcheck.NoError(t, err)
	defer serverSession.Close()
	client := sdk.NewClient(&sdk.Implementation{Name: "custom-host", Version: "1"}, nil)
	session, err := client.Connect(ctx, mustTransport(t, clientPipe, 1<<10), nil)
	testcheck.NoError(t, err)
	defer session.Close()
	_, err = session.ListTools(ctx, nil)
	testcheck.ErrorIs(t, err, nil, "frame within budget")
	_, err = session.CallTool(ctx, &sdk.CallToolParams{Name: "echo", Arguments: map[string]any{}})
	testcheck.ErrorIs(t, err, frame.ErrCapacity, "reply above the frame budget")
}

func TestOversizedCallIsRefusedBeforeDispatchAndTheSessionContinues(t *testing.T) {
	ctx := t.Context()
	server := sdk.NewServer(&sdk.Implementation{Name: "custom", Version: "1"}, nil)
	var calls atomic.Int32
	server.AddTool(&sdk.Tool{Name: "echo", InputSchema: jsonv1.RawMessage(`{"type":"object"}`)}, func(context.Context, *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		calls.Add(1)
		return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: "ok"}}}, nil
	})
	clientPipe, serverPipe := net.Pipe()
	serverSession, err := server.Connect(ctx, &sdk.IOTransport{Reader: serverPipe, Writer: serverPipe}, nil)
	testcheck.NoError(t, err)
	defer serverSession.Close()
	client := sdk.NewClient(&sdk.Implementation{Name: "custom-host", Version: "1"}, nil)
	session, err := client.Connect(ctx, mustTransport(t, clientPipe, 1<<10), nil)
	testcheck.NoError(t, err)
	defer session.Close()
	_, err = session.CallTool(ctx, &sdk.CallToolParams{Name: "echo", Arguments: map[string]any{"text": strings.Repeat("x", 1<<10)}})
	testcheck.ErrorIs(t, err, frame.ErrCapacity, "call above the frame budget")
	testcheck.ErrorIs(t, err, ErrNotSent, "call above the frame budget")
	_, err = session.CallTool(ctx, &sdk.CallToolParams{Name: "echo", Arguments: map[string]any{}})
	testcheck.ErrorIs(t, err, nil, "session after a refused call")
	testcheck.Equal(t, calls.Load(), int32(1), "refused call reached the server")
}

func TestOversizedResponseEndsTheSession(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	server := sdk.NewServer(&sdk.Implementation{Name: "custom", Version: "1"}, nil)
	clientPipe, serverPipe := net.Pipe()
	serverSession, err := server.Connect(ctx, &sdk.IOTransport{Reader: serverPipe, Writer: serverPipe}, nil)
	testcheck.NoError(t, err)
	defer serverSession.Close()
	client := sdk.NewClient(&sdk.Implementation{Name: "custom-host", Version: "1"}, &sdk.ClientOptions{
		ElicitationHandler: func(context.Context, *sdk.ElicitRequest) (*sdk.ElicitResult, error) {
			return &sdk.ElicitResult{Action: "decline", Meta: sdk.Meta{"padding": jsonv1.RawMessage(`"` + strings.Repeat("x", 1<<10) + `"`)}}, nil
		},
	})
	session, err := client.Connect(ctx, mustTransport(t, clientPipe, 1<<10), &sdk.ClientSessionOptions{ProtocolVersion: "2025-11-25"})
	testcheck.NoError(t, err)
	defer session.Close()
	_, err = serverSession.Elicit(ctx, &sdk.ElicitParams{Message: "continue"})
	testcheck.Error(t, err, "server received a reply above the frame budget")
	testcheck.NoError(t, ctx.Err())
}

type frameRead struct {
	frames [][]byte
	err    error
}

func readFrames(channel io.Reader, maximum int) frameRead {
	reader := newFrameReader(io.NopCloser(channel), maximum)
	var read frameRead
	for {
		data, err := reader.readFrameLocked()
		if err != nil {
			read.err = err
			return read
		}
		read.frames = append(read.frames, bytes.Clone(data))
	}
}

func frameErrorClass(err error) error {
	for _, class := range []error{io.EOF, io.ErrUnexpectedEOF, frame.ErrCapacity, frame.ErrContractMismatch} {
		if errors.Is(err, class) {
			return class
		}
	}
	return nil
}

func FuzzFrameReaderAdmitsOnlyCompleteBoundedValues(f *testing.F) {
	for _, seed := range []string{
		"", "\n", "{}\n", "{}\n[]\n", `{"jsonrpc":"2.0","id":1,"method":"ping"}` + "\n",
		`{"a":1,"a":2}` + "\n", "{\n}\n", "{}", "{} {}\n", "\"\xff\"\n",
		`{"padding":"` + string(bytes.Repeat([]byte("x"), 80)) + `"}` + "\n",
	} {
		f.Add([]byte(seed))
	}
	const maximum = 64
	f.Fuzz(func(t *testing.T, data []byte) {
		whole := readFrames(bytes.NewReader(data), maximum)
		split := readFrames(iotest.OneByteReader(bytes.NewReader(data)), maximum)
		class := frameErrorClass(whole.err)
		if class == nil {
			t.Fatalf("unclassified frame error: %v", whole.err)
		}
		if class != frameErrorClass(split.err) || len(whole.frames) != len(split.frames) {
			t.Fatalf("read boundaries changed admission: whole=%d %v split=%d %v", len(whole.frames), whole.err, len(split.frames), split.err)
		}
		for i, admitted := range whole.frames {
			if !bytes.Equal(admitted, split.frames[i]) {
				t.Fatalf("frame %d differs across read boundaries: %q != %q", i, admitted, split.frames[i])
			}
			if len(admitted) > maximum || admitted[len(admitted)-1] != '\n' || !jsontext.Value(admitted).IsValid() {
				t.Fatalf("admitted frame %q is not one bounded, complete JSON line", admitted)
			}
		}
	})
}

func TestHTTPTargetDistinguishesDefaultAndAbsentTransport(t *testing.T) {
	client := &http.Client{}
	target := HTTPTarget{
		Unit:     frame.UnitRef{InstallationID: "mcp", Release: framevalue.Hash([]byte("tools")), UnitID: "main"},
		Endpoint: "https://example.com/mcp", Client: client,
	}
	config := HTTPConfig{Protocol: Prompts(), MaxFrameBytes: 4096, PrepareTimeout: time.Second, Targets: []HTTPTarget{target}}
	_, err := NewHTTP(config)
	testcheck.NoError(t, err)
	client.Transport = (*http.Transport)(nil)
	_, err = NewHTTP(config)
	testcheck.ErrorIs(t, err, frame.ErrInvalid, "nil transport pointer")
}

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
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			host, export, scope := installHTTP(ctx, t, Prompts(), promptCapability(t), httpServer.URL+"/mcp", &httpClient)
			testcheck.Equal(t, authorized.Load(), 0, "install dialed an endpoint before Use admission")
			plan, err := host.Plan(ctx, framehost.PlanRequest{Roots: []frame.ExportRef{export}})
			testcheck.NoError(t, err)
			err = host.WithUse(ctx, scope, plan, func(use framehost.Use) error {
				return framehost.BorrowExport(ctx, use, export, func(ctx context.Context, service frame.Service) error {
					call := func(name string) error {
						data, err := framevalue.EncodeJSON(map[string]string{"name": name})
						if err != nil {
							return err
						}
						_, err = service.Invoke(ctx, queryInvocation(t, promptMember, data))
						return err
					}
					reached := authorized.Load()
					err := call(strings.Repeat("x", 8192))
					if refusal, refused := frame.RefusalOf(err); !refused || refusal.Code != NotSentCode {
						t.Errorf("a request that was never sent has a known outcome: %v", err)
					}
					testcheck.Equal(t, authorized.Load(), reached, "the oversized request reached the server")
					verifyPrompt(ctx, t, service)
					testcheck.ErrorIs(t, call(promptLarge), frame.ErrOutcomeUnknown, "oversize HTTP exchange")
					return nil
				})
			})
			testcheck.NoError(t, err)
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
			capability, err := frame.NewCapability("remote.command", method)
			testcheck.NoError(t, err)
			var calls, lists atomic.Int32
			identities := make(chan jsonv1.RawMessage, 2)
			server := sdk.NewServer(&sdk.Implementation{Name: "remote-command", Version: "1"}, nil)
			server.AddTool(tool, func(_ context.Context, request *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
				call := calls.Add(1)
				if call <= 2 {
					identities <- request.Params.Meta[commandIDMetadataKey]
				}
				if call == 1 {
					return &sdk.CallToolResult{StructuredContent: jsonv1.RawMessage(`{"accepted":true}`)}, nil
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
			host, export, scope := installHTTP(ctx, t, Tools(ToolConfig{MaxCatalogPages: 1}), capability, httpServer.URL, httpServer.Client())
			plan, err := host.Plan(ctx, framehost.PlanRequest{Roots: []frame.ExportRef{export}})
			testcheck.NoError(t, err)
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
							if err := jsonv1.Unmarshal(raw, &id); err != nil || id != expected {
								t.Fatalf("command identity: %q, %v", raw, err)
							}
						case <-ctx.Done():
							return ctx.Err()
						}
					}
					return nil
				})
			})
			testcheck.NoError(t, err)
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
	capability, err := frame.NewCapability("remote.lookup", method)
	testcheck.NoError(t, err)
	server := sdk.NewServer(&sdk.Implementation{Name: "stateful-peer", Version: "1"}, &sdk.ServerOptions{
		SupportedProtocolVersions: []string{"2025-11-25"},
	})
	server.AddTool(tool, func(context.Context, *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		return &sdk.CallToolResult{StructuredContent: jsonv1.RawMessage(`{"accepted":true}`)}, nil
	})
	endpoint := httptest.NewTLSServer(sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return server }, nil))
	defer endpoint.Close()
	host, export, scope := installHTTP(ctx, t, Tools(ToolConfig{MaxCatalogPages: 1}), capability, endpoint.URL, endpoint.Client())
	plan, err := host.Plan(ctx, framehost.PlanRequest{Roots: []frame.ExportRef{export}})
	testcheck.NoError(t, err)
	call := func() error {
		return host.WithUse(ctx, scope, plan, func(use framehost.Use) error {
			return framehost.BorrowExport(ctx, use, export, func(ctx context.Context, service frame.Service) error {
				_, err := service.Invoke(ctx, catalogInvocation(t, method))
				return err
			})
		})
	}
	testcheck.NoError(t, call())
	sessions := slices.Collect(server.Sessions())
	testcheck.Equal(t, len(sessions), 1, "expected one stateful session, got")
	testcheck.NoError(t, sessions[0].Close())
	if err := call(); !errors.Is(err, frame.ErrOutcomeUnknown) || !errors.Is(err, sdk.ErrSessionMissing) {
		t.Fatalf("call on expired session lost its original outcome: %v", err)
	}
	testcheck.ErrorIs(t, host.WaitRetired(ctx, export.InstallationID), nil, "expired SDK session remained published")
	testcheck.ErrorIs(t, call(), nil, "new use could not bind a fresh session")
}

func TestApprovedTextResourceOverHTTPS(t *testing.T) {
	method, err := frame.NewMethod[struct{}, string](frame.MethodConfig{Name: "policy", Kind: frame.Query, Target: approvedResource})
	testcheck.NoError(t, err)
	capability, err := frame.NewCapability("workspace.policy", method)
	testcheck.NoError(t, err)
	server := policyServer()
	httpServer := httptest.NewTLSServer(sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return server }, nil))
	defer httpServer.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	host, export, scope := installHTTP(ctx, t, TextResources(), capability, httpServer.URL, httpServer.Client())
	plan, err := host.Plan(ctx, framehost.PlanRequest{Roots: []frame.ExportRef{export}})
	testcheck.NoError(t, err)
	err = host.WithUse(ctx, scope, plan, func(use framehost.Use) error {
		return framehost.BorrowExport(ctx, use, export, func(ctx context.Context, service frame.Service) error {
			input, err := framevalue.EncodeJSON(struct{}{})
			if err != nil {
				return err
			}
			reply, err := service.Invoke(ctx, queryInvocation(t, method.Name(), input))
			want, _ := framevalue.EncodeJSON(retainedResourceText)
			if err != nil || reply != want {
				t.Fatalf("approved resource: %s, %v", reply, err)
			}
			return nil
		})
	})
	testcheck.NoError(t, err)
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

func installHTTP(ctx context.Context, t *testing.T, protocol Protocol, capability frame.Capability, endpoint string, client *http.Client) (framehost.Host, frame.ExportRef, framehost.ScopeGrant) {
	t.Helper()
	const unit, export, installation = "peer", "service", "source"
	contract, err := frame.NewPortableContract[frame.Service]("1", capability)
	testcheck.NoError(t, err)
	admission := framehost.NewAdmission()
	store, err := distribution.Open(distribution.Config{Directory: t.TempDir(), Admission: admission,
		Trust:    func(context.Context, distribution.Source, distribution.Release) error { return nil },
		Retained: func(context.Context, framevalue.Digest) (bool, error) { return false, nil },
	})
	testcheck.NoError(t, err)
	var imported framevalue.Digest
	t.Cleanup(func() {
		if imported.Validate() == nil {
			testcheck.Check(t, store.Remove(context.Background(), imported))
		}
		testcheck.Check(t, store.Close(context.Background()))
	})
	var archive bytes.Buffer
	_, err = distribution.Build(ctx, t.TempDir(), distribution.Manifest{Package: "mcp", Version: "1",
		Units: []distribution.Unit{{ID: unit, Profile: protocol.HTTPProfile(),
			Exports: []distribution.Export{{ExportDeclaration: frame.ExportDeclaration{Name: export, Contract: contract.Ref()}}}}},
	}, &archive)
	testcheck.NoError(t, err)
	path := filepath.Join(t.TempDir(), "mcp.zip")
	testcheck.NoError(t, os.WriteFile(path, archive.Bytes(), 0o600))
	lease, err := store.ImportArchive(ctx, path, new(framevalue.Hash(archive.Bytes())), nil)
	testcheck.NoError(t, err)
	defer lease.Close()
	imported = lease.Snapshot().Digest
	ref := frame.UnitRef{ReleaseRef: frame.ReleaseRef{InstallationID: installation, Release: imported}, UnitID: unit}
	driver, err := NewHTTP(HTTPConfig{Protocol: protocol, MaxFrameBytes: 4096, PrepareTimeout: 3 * time.Second,
		Targets: []HTTPTarget{{Unit: ref, Endpoint: endpoint, Client: client}},
	})
	testcheck.NoError(t, err)
	host, err := framehost.New(ctx, framehost.Config{Authority: admission, Drivers: []framehost.Driver{driver}})
	testcheck.NoError(t, err)
	t.Cleanup(func() { _, _ = host.Close(context.Background()) })
	testcheck.NoError(t, host.Register(contract))
	_, err = lease.Install(ctx, host, distribution.Installation{ID: "other", Enabled: true})
	testcheck.ErrorIs(t, err, framehost.ErrUnavailable, "unapproved archive target accepted")
	_, err = lease.Install(ctx, host, distribution.Installation{ID: installation, Enabled: true})
	testcheck.NoError(t, err)
	scope, err := admission.OpenScope(ctx, "author")
	testcheck.NoError(t, err)
	return host, ref.Export(export, contract.Ref()), scope
}
