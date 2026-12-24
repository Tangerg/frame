package runner

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"

	"github.com/Tangerg/frame/sdk/go"
)

var ErrNotDispatched = errors.New("runner: the request was not sent")

var errForeignAnswer = fmt.Errorf("%w: the runner answered for another attempt", ErrUnknown)

type Client struct {
	socket        string
	ensureStarted func(context.Context) error
}

func NewClient(socket string) (*Client, error) {
	if err := validateSocketPath(socket); err != nil {
		return nil, err
	}
	return &Client{socket: socket}, nil
}

func validateSocketPath(socket string) error {
	limit := socketPathLimit()
	if limit == 0 {
		return fmt.Errorf("%w: the runner does not support this platform", frame.ErrInvalid)
	}
	if !filepath.IsAbs(socket) || strings.ContainsRune(socket, '\x00') {
		return fmt.Errorf("%w: the socket path %q must be absolute and without NUL", frame.ErrInvalid, socket)
	}
	if len(socket) > limit {
		return fmt.Errorf("%w: the socket path %s has %d bytes; this platform allows %d", frame.ErrInvalid, socket, len(socket), limit)
	}
	return nil
}

func (c *Client) Identity(ctx context.Context) (string, error) {
	id, err := identityMethod.call(ctx, c, noParameters{})
	return string(id), err
}

func (c *Client) Fence(ctx context.Context, epoch uint64) error {
	_, err := fenceMethod.call(ctx, c, fenceRequest{Epoch: epoch})
	return err
}

func (c *Client) Launch(ctx context.Context, request LaunchRequest) (Observation, error) {
	return request.observation(launchMethod.call(ctx, c, request))
}

func (c *Client) Inspect(ctx context.Context, ref AttemptRef) (Observation, error) {
	return ref.observation(inspectMethod.call(ctx, c, ref))
}

func (c *Client) CloseAttempt(ctx context.Context, ref AttemptRef) (Observation, error) {
	return ref.observation(closeMethod.call(ctx, c, ref))
}

func (c *Client) AcknowledgeExit(ctx context.Context, receipt ExitReceipt) error {
	_, err := acknowledgeExitMethod.call(ctx, c, receipt)
	return err
}

func (c *Client) ProveAbsent(ctx context.Context, request AttemptRef) (AbsenceProof, error) {
	proof, err := proveAbsentMethod.call(ctx, c, request)
	if err == nil && proof.AttemptRef != request {
		return AbsenceProof{}, errForeignAnswer
	}
	return proof, err
}

func (ref AttemptRef) observation(observed Observation, err error) (Observation, error) {
	if observed != (Observation{}) && observed.AttemptRef != ref {
		return Observation{}, errForeignAnswer
	}
	return observed, err
}

func (m controlMethod[P, R]) call(ctx context.Context, c *Client, params P) (R, error) {
	connection, result, err := m.open(ctx, c, params)
	if err == nil {
		_ = connection.Close()
	}
	return result, err
}

func (m controlMethod[P, R]) open(ctx context.Context, c *Client, params P) (controlConnection, R, error) {
	var result R
	request, err := m.encode(params)
	if err != nil {
		return controlConnection{}, result, errors.Join(ErrNotDispatched, err)
	}
	connection, err := c.connect(ctx)
	if err != nil {
		return controlConnection{}, result, errors.Join(ErrNotDispatched, err)
	}
	line, err := connection.exchange(ctx, request)
	if err == nil {
		result, err = decodeReply[R](line)
	}
	if err != nil {
		_ = connection.Close()
		return controlConnection{}, result, err
	}
	return connection, result, nil
}

func (c *Client) connect(ctx context.Context) (controlConnection, error) {
	if err := frame.ContextError(ctx); err != nil {
		return controlConnection{}, err
	}
	if c.ensureStarted != nil {
		if err := c.ensureStarted(ctx); err != nil {
			return controlConnection{}, err
		}
	}
	connection, err := c.dial(ctx)
	if err != nil {
		return controlConnection{}, controlTransportError(ctx, err)
	}
	return newControlConnection(connection), nil
}

func (c *Client) dial(ctx context.Context) (net.Conn, error) {
	directory, err := filepath.EvalSymlinks(filepath.Dir(c.socket))
	if err != nil {
		return nil, err
	}
	if err := verifyAuthorityPath(directory); err != nil {
		return nil, err
	}
	return dialControl(ctx, filepath.Join(directory, filepath.Base(c.socket)))
}

// exchange lets the end of ctx close the connection. With an answer, the caller
// gets the connection back open, and ctx no longer affects it.
func (c controlConnection) exchange(ctx context.Context, request []byte) ([]byte, error) {
	if err := frame.ContextError(ctx); err != nil {
		return nil, errors.Join(ErrNotDispatched, err)
	}
	stop := context.AfterFunc(ctx, func() { _ = c.Close() })
	defer stop()
	if _, err := c.Write(request); err != nil {
		return nil, controlTransportError(ctx, err)
	}
	line, err := c.readLine()
	if err != nil {
		return nil, controlTransportError(ctx, err)
	}
	if !stop() {
		return nil, frame.ContextError(ctx)
	}
	return line, nil
}

func controlTransportError(ctx context.Context, err error) error {
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ECONNREFUSED) ||
		errors.Is(err, io.EOF) || errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EPIPE) {
		err = errors.Join(frame.ErrProcessUnavailable, err)
	}
	return errors.Join(err, frame.ContextError(ctx))
}

type clientAttachment struct {
	stream, control controlConnection
	closeOnce       sync.Once
	closeErr        error
}

func (a *clientAttachment) Read(p []byte) (int, error)  { return a.stream.Read(p) }
func (a *clientAttachment) Write(p []byte) (int, error) { return a.stream.Write(p) }

func (a *clientAttachment) Close() error {
	a.closeOnce.Do(func() { a.closeErr = errors.Join(a.control.Close(), a.stream.Close()) })
	return a.closeErr
}

func (c *Client) Attach(ctx context.Context, ref AttemptRef) (io.ReadWriteCloser, error) {
	control, _, err := attachControlMethod.open(ctx, c, ref)
	if err != nil {
		return nil, err
	}
	stream, _, err := attachStreamMethod.open(ctx, c, ref)
	if err != nil {
		_ = control.Close()
		return nil, err
	}
	return &clientAttachment{stream: stream, control: control}, nil
}
