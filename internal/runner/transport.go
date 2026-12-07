package runner

import (
	"bufio"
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
	"time"

	"github.com/Tangerg/frame/internal/boundedio"
	"github.com/Tangerg/frame/sdk/go"
)

const (
	maxControlBytes           = 4 << 20
	controlReadBufferBytes    = 4096
	defaultControlConnections = 128
	defaultControlTimeout     = 10 * time.Second
)

type controlMethod string

const (
	methodIdentity        controlMethod = "identity"
	methodFence           controlMethod = "fence"
	methodProveAbsent     controlMethod = "prove_absent"
	methodAcknowledgeExit controlMethod = "acknowledge_exit"
	methodLaunch          controlMethod = "launch"
	methodInspect         controlMethod = "inspect"
	methodClose           controlMethod = "close"
	methodAttachControl   controlMethod = "attach_control"
	methodAttachStream    controlMethod = "attach_stream"
)

func (s *Server) Serve(ctx context.Context, listener net.Listener) error {
	ctx, owned, err := s.admitServe(ctx, listener)
	if err != nil {
		return err
	}
	return s.serve(ctx, owned)
}

func (s *Server) serve(ctx context.Context, listener *controlListener) (returned error) {
	var workers sync.WaitGroup
	slots := make(chan struct{}, s.config.MaxControlConnections)
	stop := context.AfterFunc(ctx, func() { _ = listener.Close() })
	defer stop()
	defer func() {
		_ = listener.Close()
		workers.Wait()
		listener.serveErr = returned
		close(listener.served)
	}()
	for {
		select {
		case <-ctx.Done():
			return frame.ContextError(ctx)
		case slots <- struct{}{}:
		}
		connection, err := listener.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return frame.ContextError(ctx)
			}
			return err
		}
		release := sync.OnceFunc(func() { <-slots })
		workers.Go(func() {
			defer release()
			defer connection.Close()
			stop := context.AfterFunc(ctx, func() { _ = connection.Close() })
			defer stop()
			s.handle(ctx, connection, release)
		})
	}
}

func (s *Server) handle(ctx context.Context, connection net.Conn, release func()) {
	if err := connection.SetReadDeadline(time.Now().Add(s.config.ControlTimeout)); err != nil {
		return
	}
	reader := bufio.NewReaderSize(connection, controlReadBufferBytes)
	request, err := readRequest(reader)
	if err != nil {
		_ = s.writeAcknowledgment(connection, err)
		return
	}
	if err := connection.SetReadDeadline(time.Time{}); err != nil {
		return
	}
	switch request := request.(type) {
	case attachControlRequest:
		s.serveAttachmentControl(ctx, connection, reader, request.AttemptRef, release)
		return
	case attachStreamRequest:
		s.serveAttachmentStream(ctx, connection, reader, request.AttemptRef, release)
		return
	}
	response, err := s.respond(ctx, request)
	_ = s.writeReply(connection, response, err)
}

func (s *Server) respond(ctx context.Context, request controlRequest) (controlResult, error) {
	switch request := request.(type) {
	case identityRequest:
		identity, err := s.Identity(ctx)
		if err != nil {
			return nil, err
		}
		return identity, nil
	case fenceRequest:
		return acknowledged(s.Fence(ctx, request.Epoch))
	case proveAbsentRequest:
		proof, err := s.ProveAbsent(ctx, request.AttemptRef)
		if err != nil {
			return nil, err
		}
		return proof, nil
	case acknowledgeExitRequest:
		return acknowledged(s.AcknowledgeExit(ctx, request.ExitReceipt))
	case launchControlRequest:
		result, err := s.Launch(ctx, request.LaunchRequest)
		return observed(result.Observation, err)
	case inspectRequest:
		return observed(s.Inspect(ctx, request.AttemptRef))
	case closeRequest:
		return observed(s.CloseAttempt(ctx, request.AttemptRef))
	default:
		return nil, frame.ErrInvalid
	}
}

// observed reports an observation even beside an error, so a failed close
// still tells the caller the attempt's current state.
func observed(observation Observation, err error) (controlResult, error) {
	if observation.AttemptID == "" {
		return nil, err
	}
	return observation, err
}

func (s *Server) attach(ref AttemptRef, control net.Conn) (*attachment, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	live, err := s.attachableProcess(ref)
	if err != nil {
		return nil, err
	}
	if live.attachment != nil {
		return nil, ErrAttached
	}
	attached := &attachment{stdin: live.stdin, stdout: live.stdout, control: control}
	live.stdout = nil
	live.attachment = attached
	return attached, nil
}

func (s *Server) attachStream(ref AttemptRef, connection net.Conn) (*attachment, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	live, err := s.attachableProcess(ref)
	if err != nil {
		return nil, err
	}
	if live.attachment == nil {
		return nil, fmt.Errorf("%w: attachment control is required", frame.ErrInvalid)
	}
	return live.attachment, live.attachment.bindStream(connection)
}

func (s *Server) attachableProcess(ref AttemptRef) (*process, error) {
	if err := ref.Validate(); err != nil {
		return nil, err
	}
	if s.shutdown.Load() != nil {
		return nil, frame.ErrClosed
	}
	item, err := s.originalAttempt(ref)
	if err != nil {
		return nil, err
	}
	if item.uncommitted || item.Observation.State == Unknown {
		return nil, ErrUnknown
	}
	if item.Observation.State == Exited || item.Observation.State == NotCreated {
		return nil, frame.ErrProcessUnavailable
	}
	live := s.processes[ref.AttemptID]
	if live == nil || live.closeState == processWaitUnconfirmed {
		return nil, ErrUnknown
	}
	if live.closeState != processOpen {
		return nil, frame.ErrProcessUnavailable
	}
	return live, nil
}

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

func (c *Client) Identity(ctx context.Context) (Identity, error) {
	response, _, err := c.request(ctx, identityRequest{})
	if err != nil {
		return Identity{}, err
	}
	return response.(Identity), nil
}

func (c *Client) Fence(ctx context.Context, epoch uint64) error {
	_, _, err := c.request(ctx, fenceRequest{Epoch: epoch})
	return err
}
func (c *Client) Launch(ctx context.Context, request LaunchRequest) (LaunchResult, error) {
	response, dispatch, err := c.request(ctx, launchControlRequest{request})
	if dispatch == controlNotDispatched {
		return request.notDispatched(), err
	}
	observation, err := request.AttemptRef.observation(response, err)
	return LaunchResult{Observation: observation}, err
}
func (c *Client) Inspect(ctx context.Context, ref AttemptRef) (Observation, error) {
	response, _, err := c.request(ctx, inspectRequest{ref})
	return ref.observation(response, err)
}
func (c *Client) CloseAttempt(ctx context.Context, ref AttemptRef) (Observation, error) {
	response, _, err := c.request(ctx, closeRequest{ref})
	return ref.observation(response, err)
}

func (c *Client) AcknowledgeExit(ctx context.Context, receipt ExitReceipt) error {
	_, _, err := c.request(ctx, acknowledgeExitRequest{receipt})
	return err
}

func (c *Client) ProveAbsent(ctx context.Context, request AttemptRef) (AbsenceProof, error) {
	response, _, err := c.request(ctx, proveAbsentRequest{request})
	if err != nil {
		return AbsenceProof{}, err
	}
	proof := response.(AbsenceProof)
	if proof.Validate(request) != nil {
		return AbsenceProof{}, ErrUnknown
	}
	return proof, nil
}

// An observation can accompany a failure, but only the requested execution
// can supply either its state or its exit evidence.
func (ref AttemptRef) observation(response controlResult, err error) (Observation, error) {
	if response == nil {
		return Observation{}, err
	}
	observation := response.(Observation)
	if observation.AttemptRef != ref {
		return Observation{}, ErrUnknown
	}
	return observation, err
}

type controlDispatch uint8

const (
	controlDispatchUnknown controlDispatch = iota
	controlNotDispatched
)

func (c *Client) prepareRequest(ctx context.Context, request controlRequest) ([]byte, error) {
	if err := frame.ContextError(ctx); err != nil {
		return nil, err
	}
	data, err := encodeRequest(request)
	if err != nil {
		return nil, err
	}
	if c.ready != nil {
		if err := c.ready(ctx); err != nil {
			return nil, err
		}
	}
	return data, nil
}

func (c *Client) request(ctx context.Context, request controlRequest) (controlResult, controlDispatch, error) {
	data, err := c.prepareRequest(ctx, request)
	if err != nil {
		return nil, controlNotDispatched, err
	}
	connection, err := c.dial(ctx)
	if err != nil {
		return nil, controlNotDispatched, controlTransportError(ctx, err)
	}
	defer connection.Close()
	return exchangeControl(ctx, connection, request.method(), data)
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

func exchangeControl(ctx context.Context, connection net.Conn, method controlMethod, data []byte) (controlResult, controlDispatch, error) {
	stop := context.AfterFunc(ctx, func() { _ = connection.Close() })
	defer stop()
	if err := frame.ContextError(ctx); err != nil {
		return nil, controlNotDispatched, err
	}
	// Once Write starts, a transport error cannot establish how much the original
	// runner accepted. Only that runner's observation can settle this invocation.
	if err := writeControl(connection, data); err != nil {
		return nil, controlDispatchUnknown, controlTransportError(ctx, err)
	}
	line, err := readLine(bufio.NewReader(connection))
	if err != nil {
		return nil, controlDispatchUnknown, controlTransportError(ctx, err)
	}
	response, err := decodeResponse(line, method)
	return response, controlDispatchUnknown, err
}

type clientAttachment struct {
	stream    net.Conn
	reader    *bufio.Reader
	control   net.Conn
	closeOnce sync.Once
	closeErr  error
}

func (a *clientAttachment) Read(p []byte) (int, error)  { return a.reader.Read(p) }
func (a *clientAttachment) Write(p []byte) (int, error) { return a.stream.Write(p) }

func (a *clientAttachment) Close() error {
	a.closeOnce.Do(func() { a.closeErr = errors.Join(a.control.Close(), a.stream.Close()) })
	return a.closeErr
}

func (c *Client) Attach(ctx context.Context, ref AttemptRef) (result io.ReadWriteCloser, err error) {
	request := attachControlRequest{ref}
	data, err := c.prepareRequest(ctx, request)
	if err != nil {
		return nil, err
	}
	control, _, err := c.openAttachmentConnection(ctx, request.method(), data)
	if err != nil {
		return nil, err
	}
	stop := context.AfterFunc(ctx, func() { _ = control.Close() })
	defer func() {
		stop()
		if cause := frame.ContextError(ctx); cause != nil {
			err = errors.Join(err, cause)
		}
		if err != nil {
			_ = control.Close()
			if result != nil {
				_ = result.Close()
				result = nil
			}
		}
	}()
	streamRequest := attachStreamRequest{ref}
	data, err = encodeRequest(streamRequest)
	if err != nil {
		return nil, err
	}
	stream, reader, err := c.openAttachmentConnection(ctx, streamRequest.method(), data)
	if err != nil {
		return nil, err
	}
	return &clientAttachment{stream: stream, reader: reader, control: control}, nil
}

func (c *Client) openAttachmentConnection(ctx context.Context, method controlMethod, data []byte) (net.Conn, *bufio.Reader, error) {
	connection, err := c.dial(ctx)
	if err != nil {
		return nil, nil, errors.Join(err, frame.ContextError(ctx))
	}
	stop := context.AfterFunc(ctx, func() { _ = connection.Close() })
	if err := writeControl(connection, data); err != nil {
		stop()
		_ = connection.Close()
		return nil, nil, errors.Join(err, frame.ContextError(ctx))
	}
	reader := bufio.NewReader(connection)
	line, err := readLine(reader)
	if err == nil {
		_, err = decodeResponse(line, method)
	}
	stop()
	if cause := frame.ContextError(ctx); cause != nil {
		err = errors.Join(err, cause)
	}
	if err != nil {
		_ = connection.Close()
		return nil, nil, err
	}
	return connection, reader, nil
}

func readLine(reader *bufio.Reader) ([]byte, error) {
	return boundedio.ReadLine(reader, maxControlBytes)
}

func writeControl(writer io.Writer, data []byte) error {
	n, err := writer.Write(data)
	if err == nil && n != len(data) {
		return io.ErrShortWrite
	}
	return err
}

const unclassifiedControlError = "failed"

var controlErrors = []struct {
	code string
	err  error
}{
	{"unknown", ErrUnknown}, {"conflict", ErrConflict}, {"fenced", ErrFenced}, {"attached", ErrAttached},
	{"not_found", ErrNotFound}, {"unavailable", frame.ErrProcessUnavailable}, {"closed", frame.ErrClosed}, {"capacity", frame.ErrCapacity}, {"invalid", frame.ErrInvalid},
}

func errorCode(err error) string {
	for _, category := range controlErrors {
		if errors.Is(err, category.err) {
			return category.code
		}
	}
	return unclassifiedControlError
}
