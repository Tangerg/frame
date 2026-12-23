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

// ErrNotDispatched proves that this invocation never wrote its request. It says
// nothing about an earlier invocation of the same request.
var ErrNotDispatched = errors.New("runner: request was not dispatched")

type Client struct {
	socket string
	// ready runs after a request is admitted and before it is dispatched. A
	// Daemon's client joins that daemon's one startup; a dialed endpoint has none.
	ready func(context.Context) error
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
		return fmt.Errorf("%w: runner control transport is unsupported on this platform", frame.ErrInvalid)
	}
	if !filepath.IsAbs(socket) || strings.ContainsRune(socket, '\x00') {
		return fmt.Errorf("%w: runner socket path must be absolute and contain no NUL", frame.ErrInvalid)
	}
	if len(socket) > limit {
		return fmt.Errorf("%w: runner socket path exceeds the platform limit of %d bytes", frame.ErrInvalid, limit)
	}
	return nil
}

func (c *Client) Identity(ctx context.Context) (Identity, error) {
	return identityMethod.call(ctx, c, noParameters{})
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
		return AbsenceProof{}, ErrUnknown
	}
	return proof, err
}

// An observation can accompany a failure, but only the requested execution
// can supply either its state or its exit evidence.
func (ref AttemptRef) observation(observed Observation, err error) (Observation, error) {
	if observed != (Observation{}) && observed.AttemptRef != ref {
		return Observation{}, ErrUnknown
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

// open sends one request and returns the connection that carried its reply.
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
	if c.ready != nil {
		if err := c.ready(ctx); err != nil {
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

// exchange closes the connection of a caller that stops waiting.
func (c controlConnection) exchange(ctx context.Context, request []byte) ([]byte, error) {
	if err := frame.ContextError(ctx); err != nil {
		return nil, errors.Join(ErrNotDispatched, err)
	}
	stop := context.AfterFunc(ctx, func() { _ = c.Close() })
	defer stop()
	// Once Write starts, a transport error cannot establish how much the original
	// runner accepted. Only that runner's observation can settle this invocation.
	if _, err := c.Write(request); err != nil {
		return nil, controlTransportError(ctx, err)
	}
	line, err := c.readLine()
	if err != nil {
		return nil, controlTransportError(ctx, err)
	}
	return line, nil
}

// A disconnected control transport can return to the same authority. A
// decoded refusal or malformed response supplies no such guarantee.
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
	attached := &clientAttachment{stream: stream, control: control}
	// A cancellation that raced the last reply may have closed its connection.
	if err := frame.ContextError(ctx); err != nil {
		_ = attached.Close()
		return nil, err
	}
	return attached, nil
}
