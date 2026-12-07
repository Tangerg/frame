package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"testing/iotest"
	"time"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go"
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

func connectToolClient(t *testing.T, ctx context.Context, channel io.ReadWriteCloser) *sessionBinding {
	t.Helper()
	c := &sessionBinding{maximum: 1 << 20, admit: func(context.Context, *sdk.Client, *sdk.ClientSession) error { return nil }}
	_, err := c.Connect(ctx, channel)
	testcheck.NoError(t, err)
	t.Cleanup(func() { _ = c.Close(context.Background()) })
	return c
}

func TestTransportRequiresAFrameBudget(t *testing.T) {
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
	} {
		if transport, err := NewTransport(test.channel, test.maximum); !errors.Is(err, frame.ErrInvalid) || transport != nil {
			t.Fatalf("%s: got %v, %v", test.name, transport, err)
		}
	}
}

func TestTransportTransfersItsAttachedStreamOnce(t *testing.T) {
	attached, other := net.Pipe()
	defer other.Close()
	transport := mustTransport(t, attached, 256)
	copied := *transport
	original, err := transport.Connect(t.Context())
	testcheck.NoError(t, err)
	defer original.Close()
	if duplicate, err := copied.Connect(t.Context()); !errors.Is(err, frame.ErrClosed) || duplicate != nil {
		if duplicate != nil {
			defer duplicate.Close()
		}
		t.Fatalf("a copy added another SDK reader to the original stream: %v", err)
	}
	written := make(chan error, 1)
	go func() {
		_, err := io.WriteString(other, `{"jsonrpc":"2.0","id":1,"method":"ping"}`+"\n")
		written <- err
	}()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if _, err := original.Read(ctx); err != nil {
		t.Fatalf("the original SDK reader lost its attachment: %v", err)
	}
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
		{name: "exact numeric lexeme", input: `{"jsonrpc":"2.0","id":1,"method":"ping","params":{"value":9.007199254740993e15}}` + "\n", accepted: 1, failure: io.EOF},
		{name: "paired surrogate", input: `{"jsonrpc":"2.0","id":1,"method":"\ud834\udd1e"}` + "\n", accepted: 1, failure: io.EOF},
		{name: "nested arrays", input: `{"jsonrpc":"2.0","id":1,"result":{"items":[1,[],{}]}}` + "\n", accepted: 1, failure: io.EOF},
		{name: "call batch", input: `[{"jsonrpc":"2.0","id":1,"method":"ping"},{"jsonrpc":"2.0","id":2,"method":"ping"}]` + "\n", failure: frame.ErrContractMismatch},
		{name: "notification batch", input: `[{"jsonrpc":"2.0","method":"notifications/initialized"}]` + "\n", failure: frame.ErrContractMismatch},
		{name: "response batch", input: `[{"jsonrpc":"2.0","id":1,"result":{}}]` + "\n", failure: frame.ErrContractMismatch},
		{name: "empty batch", input: "[]\n", failure: frame.ErrContractMismatch},
		{name: "null", input: "null\n", failure: frame.ErrContractMismatch},
		{name: "boolean", input: "true\n", failure: frame.ErrContractMismatch},
		{name: "number", input: "1\n", failure: frame.ErrContractMismatch},
		{name: "string", input: "\"message\"\n", failure: frame.ErrContractMismatch},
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
		{name: "duplicate schema member", input: `{"jsonrpc":"2.0","id":1,"result":{"inputSchema":{"type":"number","type":"string"}}}` + "\n", failure: frame.ErrContractMismatch},
		{name: "unpaired surrogate", input: `{"jsonrpc":"2.0","id":1,"method":"\ud800"}` + "\n", failure: frame.ErrContractMismatch},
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

// Observing Done synchronizes the test with entry to the write queue.
type queuedContext struct {
	context.Context
	observe func()
}

func (q queuedContext) Done() <-chan struct{} { q.observe(); return q.Context.Done() }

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
	if _, err := bufio.NewReader(to).ReadBytes('\n'); err != nil {
		t.Fatalf("active frame lost: %v", err)
	}
	if err := <-first; err != nil {
		t.Fatalf("active write: %v", err)
	}
	read := make(chan error, 1)
	go func() { _, err := conn.Read(t.Context()); read <- err }()
	if _, err := io.WriteString(to, `{"jsonrpc":"2.0","id":1,"result":{}}`+"\n"); err != nil {
		t.Fatalf("response stream closed: %v", err)
	}
	if err := <-read; err != nil {
		t.Fatalf("other call lost its response: %v", err)
	}
}

// A custom protocol keeps its own client and methods while the stream gets
// this package's frame admission.
func TestCustomProtocolClientConnectsThroughTransport(t *testing.T) {
	ctx := t.Context()
	server := sdk.NewServer(&sdk.Implementation{Name: "custom", Version: "1"}, nil)
	server.AddTool(&sdk.Tool{Name: "echo", InputSchema: json.RawMessage(`{"type":"object"}`)}, func(context.Context, *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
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
	if _, err := session.ListTools(ctx, nil); err != nil {
		t.Fatalf("frame within budget: %v", err)
	}
	_, err = session.CallTool(ctx, &sdk.CallToolParams{Name: "echo", Arguments: map[string]any{}})
	testcheck.ErrorIs(t, err, frame.ErrCapacity, "reply above the frame budget")
}

type frameRead struct {
	frames [][]byte
	err    error
}

func readFrames(channel io.Reader, maximum int) frameRead {
	reader := newFrameReader(io.NopCloser(channel), maximum)
	var read frameRead
	for {
		data, err := reader.readFrame()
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
