// Package mcp connects the exports of a unit to the tools, prompts and text
// resources of an MCP server. What the server offers beyond the unit's
// declaration stays unreachable.
package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"
	"sync"

	"github.com/Tangerg/frame/internal/boundedio"
	"github.com/Tangerg/frame/sdk/go"
	"github.com/Tangerg/go-sdk/jsonrpc"
	sdk "github.com/Tangerg/go-sdk/mcp"
	"github.com/samber/lo"
)

// Transport carries one MCP session over a stream. It rejects an inbound frame
// that exceeds the frame limit or is not one JSON-RPC object. Canceling a write
// that has started closes the stream, because the peer may hold part of the
// frame. Closing the stream does not stop the process behind it.
//
// A custom [transport.Protocol] connects its own SDK client through a Transport
// in [transport.Connection.Connect].
type Transport struct{ attachment *streamAttachment }

type streamAttachment struct {
	mu      sync.Mutex
	channel io.ReadWriteCloser
	maximum int
}

func (a *streamAttachment) take() io.ReadWriteCloser {
	a.mu.Lock()
	defer a.mu.Unlock()
	channel := a.channel
	a.channel = nil
	return channel
}

// NewTransport wraps the stream of an attached process. maxFrameBytes is the
// limit that the driver passed to [transport.Protocol.Prepare].
func NewTransport(channel io.ReadWriteCloser, maxFrameBytes int) (*Transport, error) {
	if lo.IsNil(channel) {
		return nil, fmt.Errorf("%w: a Transport needs a stream", frame.ErrInvalid)
	}
	if maxFrameBytes <= 0 {
		return nil, fmt.Errorf("%w: a Transport needs a positive maxFrameBytes", frame.ErrInvalid)
	}
	return &Transport{attachment: &streamAttachment{channel: channel, maximum: maxFrameBytes}}, nil
}

const sdkFrameLimitDisabled = -1

func (t *Transport) Connect(ctx context.Context) (sdk.Connection, error) {
	if err := frame.ContextError(ctx); err != nil {
		return nil, err
	}
	if t == nil || t.attachment == nil {
		return nil, fmt.Errorf("%w: a Transport comes from NewTransport", frame.ErrInvalid)
	}
	channel := t.attachment.take()
	if channel == nil {
		return nil, fmt.Errorf("%w: a Transport connects only once", frame.ErrClosed)
	}
	maximum := t.attachment.maximum
	writer := &frameWriter{stream: channel, maximum: maximum}
	transport := &sdk.IOTransport{Reader: newFrameReader(channel, maximum), Writer: writer, MaxLineLength: sdkFrameLimitDisabled}
	return transport.Connect(ctx)
}

type frameReader struct {
	mu      sync.Mutex
	channel io.ReadCloser
	lines   *bufio.Reader
	maximum int
	pending []byte
	err     error
}

const pipeCapacity = 64 << 10

func newFrameReader(channel io.ReadCloser, maximum int) *frameReader {
	return &frameReader{channel: channel, lines: bufio.NewReaderSize(channel, pipeCapacity), maximum: maximum}
}

func (r *frameReader) Read(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(p) == 0 {
		return 0, nil
	}
	if len(r.pending) == 0 && r.err == nil {
		r.pending, r.err = r.readFrameLocked()
	}
	if r.err != nil {
		r.pending, r.lines = nil, nil
		return 0, r.err
	}
	n := copy(p, r.pending)
	r.pending = r.pending[n:]
	if len(r.pending) == 0 {
		r.pending = nil
	}
	return n, nil
}

func (r *frameReader) readFrameLocked() ([]byte, error) {
	line, err := boundedio.ReadLine(r.lines, r.maximum)
	if errors.Is(err, boundedio.ErrTooLarge) {
		return nil, frameSizeError(r.maximum)
	}
	if err != nil {
		return nil, err
	}
	payload := jsontext.Value(line)
	if !payload.IsValid() || payload.Kind() != '{' {
		return nil, fmt.Errorf("%w: the MCP server sent a line that is not one JSON object; it must not print to its standard output", frame.ErrContractMismatch)
	}
	return line, nil
}

func (r *frameReader) Close() error {
	err := r.channel.Close()
	r.mu.Lock()
	r.pending, r.lines, r.err = nil, nil, io.EOF
	r.mu.Unlock()
	return err
}

// ErrNotSent means that the transport refused a request before writing it, so
// the peer never received it. After any other error the outcome of a call is
// unknown.
var ErrNotSent = errors.New("mcp: the request was not sent")

// NotSentCode is the code of the [frame.Refusal] that a call returns if its
// request exceeds the frame limit.
const NotSentCode = "mcp_not_sent"

func callError(ctx context.Context, err error) error {
	if errors.Is(err, ErrNotSent) {
		return &frame.Refusal{Code: NotSentCode, Message: "the request to the MCP server exceeds MaxFrameBytes"}
	}
	return fmt.Errorf("%w: %w", frame.ErrOutcomeUnknown, errors.Join(err, frame.ContextError(ctx)))
}

func frameSizeError(maximum int) error {
	return fmt.Errorf("%w: the MCP message has more than %d bytes", frame.ErrCapacity, maximum)
}

func tooLargeToSend(maximum int) error {
	return fmt.Errorf("%w: %w", ErrNotSent, frameSizeError(maximum))
}

type frameWriter struct {
	stream  io.Writer
	maximum int
}

func (w *frameWriter) Write(frameBytes []byte) (int, error) {
	if len(frameBytes) > w.maximum {
		if isRequest(frameBytes) {
			return 0, fmt.Errorf("%w: %w", tooLargeToSend(w.maximum), jsonrpc.ErrRejected)
		}
		return 0, frameSizeError(w.maximum)
	}
	n, err := w.stream.Write(frameBytes)
	if err == nil && n != len(frameBytes) {
		err = io.ErrShortWrite
	}
	return n, err
}

func isRequest(frameBytes []byte) bool {
	decoder := jsontext.NewDecoder(bytes.NewReader(frameBytes))
	if token, err := decoder.ReadToken(); err != nil || token.Kind() != '{' {
		return false
	}
	for decoder.PeekKind() == '"' {
		name, err := decoder.ReadToken()
		if err != nil {
			return false
		}
		if name.String() == "method" {
			return true
		}
		if decoder.SkipValue() != nil {
			return false
		}
	}
	return false
}

func (*frameWriter) Close() error { return nil }
