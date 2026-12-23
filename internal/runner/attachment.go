package runner

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"

	"github.com/Tangerg/frame/sdk/go"
)

type attachment struct {
	stdin   io.Writer
	stdout  io.ReadCloser
	control net.Conn
	mu      sync.Mutex
	stream  net.Conn
	closed  bool
	err     error
}

func (a *attachment) Close() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.closeLocked()
}

func (a *attachment) closeLocked() error {
	if !a.closed {
		a.closed = true
		a.err = errors.Join(a.control.Close(), a.stdout.Close())
		if a.stream != nil {
			a.err = errors.Join(a.err, a.stream.Close())
		}
	}
	return a.err
}

func (a *attachment) bindStream(connection net.Conn) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closed {
		return frame.ErrProcessUnavailable
	}
	if a.stream != nil {
		return ErrAttached
	}
	a.stream = connection
	return nil
}

func (a *attachment) closeUnconnected() {
	a.mu.Lock()
	defer a.mu.Unlock()
	// A connected reader owns draining the child's final output before closing.
	if a.stream == nil {
		_ = a.closeLocked()
	}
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
	if s.shutdown.Started() {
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

func (s *Server) serveAttachmentControl(ctx context.Context, connection *servedConnection, ref AttemptRef) {
	attached, err := s.attach(ref, connection)
	if err != nil {
		connection.refuse(err)
		return
	}
	defer func() {
		_ = attached.Close()
		_, _ = s.CloseAttempt(context.Background(), ref)
	}()
	stop := context.AfterFunc(ctx, func() { _ = attached.Close() })
	defer stop()
	if err := connection.keep(); err != nil {
		return
	}
	// Stdin backpressure can hide data-stream EOF. This connection carries no
	// payload, so losing the host always reaches the original attempt's close path.
	var unexpected [1]byte
	_, _ = io.ReadFull(connection, unexpected[:])
}

func (s *Server) serveAttachmentStream(ctx context.Context, connection *servedConnection, ref AttemptRef) {
	attached, err := s.attachStream(ref, connection)
	if err != nil {
		connection.refuse(err)
		return
	}
	defer attached.Close()
	stop := context.AfterFunc(ctx, func() { _ = attached.Close() })
	defer stop()
	if err := connection.keep(); err != nil {
		return
	}
	inputDone := make(chan struct{})
	go func() {
		defer close(inputDone)
		_, _ = io.Copy(attached.stdin, connection.reader)
	}()
	// The child can stop reading before its final output is delivered. The
	// original control connection still detects a lost host during either copy.
	_, _ = io.Copy(connection.Conn, attached.stdout)
	_ = attached.Close()
	// Closing control advances CloseAttempt independently of a blocked stdin
	// writer. Its original owner closes stdin before this join can complete.
	<-inputDone
}
