// Package mcp binds explicitly declared Frame services to MCP peers on the
// process driver's attached stream. Neither discovery nor a peer chooses grants.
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

	frame "github.com/Tangerg/frame/sdk/go"
	"github.com/Tangerg/go-sdk/jsonrpc"
	sdk "github.com/Tangerg/go-sdk/mcp"
	"github.com/samber/lo"
)

// Transport carries one MCP session over the stream a process driver attached
// for one execution, under this package's wire profile. Each inbound frame is
// admitted whole, terminator included, within the frame budget and as exactly
// one strict JSON-RPC object before the SDK interprets it; each outbound frame stays
// within the same budget. Canceling a queued write leaves the active sender and
// readers alone. Canceling a write whose bytes are moving closes the stream,
// because the peer may already hold part of the frame.
//
// A custom [process.Protocol] connects its own SDK client through Transport in
// [process.Connection.Connect], so its methods and handlers get the same
// admission as [Tools]. Transport neither launches nor releases the process:
// closing it closes the attached stream, and the driver alone establishes exit.
type Transport struct{ attachment *streamAttachment }

// Copies of a Transport share the transfer. Two SDK connections would start
// two independent readers on the same original stream.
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

// NewTransport binds the attached channel to the frame budget the driver passed
// to [process.Protocol.Prepare].
func NewTransport(channel io.ReadWriteCloser, maxFrameBytes int) (*Transport, error) {
	if lo.IsNil(channel) {
		return nil, fmt.Errorf("%w: transport requires an attached stream", frame.ErrInvalid)
	}
	if maxFrameBytes <= 0 {
		return nil, fmt.Errorf("%w: transport requires a positive frame budget", frame.ErrInvalid)
	}
	return &Transport{attachment: &streamAttachment{channel: channel, maximum: maxFrameBytes}}, nil
}

const sdkFrameLimitDisabled = -1

func (t *Transport) Connect(ctx context.Context) (sdk.Connection, error) {
	if err := frame.ContextError(ctx); err != nil {
		return nil, err
	}
	if t == nil || t.attachment == nil {
		return nil, frame.ErrInvalid
	}
	channel := t.attachment.take()
	if channel == nil {
		return nil, fmt.Errorf("%w: MCP stream was already attached", frame.ErrClosed)
	}
	maximum := t.attachment.maximum
	writer := &frameWriter{channel: channel, maximum: maximum}
	transport := &sdk.IOTransport{Reader: newFrameReader(channel, maximum), Writer: writer, MaxLineLength: sdkFrameLimitDisabled}
	return transport.Connect(ctx)
}

// Admit the complete newline-delimited frame before the SDK can decode a prefix.
// The adapter owns byte admission; the SDK alone owns JSON-RPC interpretation.
type frameReader struct {
	mu      sync.Mutex
	channel io.ReadCloser
	scanner *bufio.Scanner
	maximum int
	pending []byte
	err     error
}

func newFrameReader(channel io.ReadCloser, maximum int) *frameReader {
	reader := &frameReader{channel: channel, scanner: bufio.NewScanner(channel), maximum: maximum}
	reader.scanner.Buffer(make([]byte, min(maximum, bufio.MaxScanTokenSize)), maximum)
	reader.scanner.Split(reader.splitFrame)
	return reader
}

func (r *frameReader) Read(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(p) == 0 {
		return 0, nil
	}
	if len(r.pending) == 0 && r.err == nil {
		r.pending, r.err = r.readFrame()
	}
	if r.err != nil {
		r.pending, r.scanner = nil, nil
		return 0, r.err
	}
	n := copy(p, r.pending)
	r.pending = r.pending[n:]
	if len(r.pending) == 0 {
		r.pending = nil
	}
	return n, nil
}

func (r *frameReader) readFrame() ([]byte, error) {
	if r.scanner.Scan() {
		return r.scanner.Bytes(), nil
	}
	if err := r.scanner.Err(); err != nil {
		return nil, err
	}
	return nil, io.EOF
}

func (r *frameReader) splitFrame(data []byte, atEOF bool) (int, []byte, error) {
	if end := bytes.IndexByte(data, '\n'); end >= 0 {
		size := end + 1
		if size > r.maximum {
			return 0, nil, frameSizeError(r.maximum)
		}
		// Batch decoding would retain requests and unfinished replies outside
		// the SDK's original request budget. Strict JSON also prevents ambiguous
		// names and malformed Unicode from changing during SDK decoding.
		payload := jsontext.Value(data[:size])
		if !payload.IsValid() || payload.Kind() != '{' {
			return 0, nil, fmt.Errorf("%w: MCP frame must contain one complete JSON-RPC object", frame.ErrContractMismatch)
		}
		return size, data[:size], nil
	}
	if len(data) >= r.maximum {
		return 0, nil, frameSizeError(r.maximum)
	}
	if atEOF && len(data) > 0 {
		return 0, nil, io.ErrUnexpectedEOF
	}
	return 0, nil, nil
}

func (r *frameReader) Close() error {
	// Interrupt the blocked read before joining its access to the frame buffer.
	err := r.channel.Close()
	r.mu.Lock()
	r.pending, r.scanner, r.err = nil, nil, io.EOF
	r.mu.Unlock()
	return err
}

// ErrNotSent marks a request the transport refused before writing it, so the
// peer never received it. Any other failure of a sent call leaves its outcome
// to the caller.
var ErrNotSent = errors.New("mcp: request was not sent")

func frameSizeError(maximum int) error {
	return fmt.Errorf("%w: MCP frame exceeds %d bytes", frame.ErrCapacity, maximum)
}

// The SDK issues one synchronous Write per complete JSON-RPC frame and owns
// its cancellation: a canceled queued write never starts, and canceling the
// active one closes the transport, which interrupts this shared stream through
// its read half. The adapter owns only the outbound frame budget.
type frameWriter struct {
	channel io.ReadWriteCloser
	maximum int
}

// An oversized request or notification was never dispatched, so its sender
// receives the refusal and the session continues. An oversized response
// answers a call that already ran; the stream fails, as on the process wire,
// rather than leave the peer waiting for a reply that cannot arrive.
func (w *frameWriter) Write(frameBytes []byte) (int, error) {
	if len(frameBytes) > w.maximum {
		if dispatchable(frameBytes) {
			return 0, fmt.Errorf("%w: %w: %w", ErrNotSent, frameSizeError(w.maximum), jsonrpc.ErrRejected)
		}
		return 0, frameSizeError(w.maximum)
	}
	n, err := w.channel.Write(frameBytes)
	if err == nil && n != len(frameBytes) {
		err = io.ErrShortWrite
	}
	return n, err
}

func dispatchable(frameBytes []byte) bool {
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

// A duplex stream has a single descriptor. The SDK closes it via its read half.
func (*frameWriter) Close() error { return nil }
