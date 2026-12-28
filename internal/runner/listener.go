package runner

import (
	"context"
	"errors"
	"fmt"
	"net"
	"path/filepath"

	"github.com/Tangerg/frame/internal/operation"
	"github.com/Tangerg/frame/sdk/go"
)

type controlListener struct {
	owner    *Server
	endpoint net.Listener
	verify   func() error
	closed   bool
	closeErr error
	cancel   context.CancelFunc
	served   *operation.Completion[struct{}]
}

func (l *controlListener) Accept() (net.Conn, error) { return l.endpoint.Accept() }
func (l *controlListener) Addr() net.Addr            { return l.endpoint.Addr() }

func (l *controlListener) Close() error {
	l.owner.mu.Lock()
	defer l.owner.mu.Unlock()
	return l.closeLocked()
}

func (l *controlListener) closeLocked() error {
	if l.closed {
		return l.closeErr
	}
	l.closed = true
	if l.cancel != nil {
		l.cancel()
	}
	l.closeErr = l.endpoint.Close()
	return l.closeErr
}

func (l *controlListener) releasedLocked() bool {
	return l.closed && (l.served == nil || l.served.Completed())
}

func (s *Server) Listen(socket string) (net.Listener, error) {
	if err := validateSocketPath(socket); err != nil {
		return nil, err
	}
	directory, err := filepath.EvalSymlinks(filepath.Dir(socket))
	if err != nil {
		return nil, err
	}
	if directory != s.config.Directory {
		return nil, fmt.Errorf("runner: the socket must be in the state directory %s", s.config.Directory)
	}
	socket = filepath.Join(directory, filepath.Base(socket))
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.shutdown.Started() {
		return nil, errRunnerClosed
	}
	if s.listener != nil && !s.listener.releasedLocked() {
		return nil, fmt.Errorf("%w: the runner already listens", ErrConflict)
	}
	if err := s.verifyDirectoryLocked(); err != nil {
		return nil, err
	}
	listener, verify, err := listenControl(s.directory, socket)
	if err != nil {
		return nil, err
	}
	owned := &controlListener{owner: s, endpoint: listener, verify: verify}
	if err := s.verifyDirectoryLocked(); err != nil {
		return nil, errors.Join(err, owned.closeLocked())
	}
	s.listener = owned
	return s.listener, nil
}

func (s *Server) admitServe(ctx context.Context, listener net.Listener) (context.Context, *controlListener, error) {
	owned, ok := listener.(*controlListener)
	if !ok || owned == nil || owned.owner != s {
		return nil, nil, fmt.Errorf("%w: the listener is not one of this runner", frame.ErrInvalid)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.shutdown.Started() {
		return nil, nil, errRunnerClosed
	}
	if owned != s.listener || owned.served != nil {
		return nil, nil, fmt.Errorf("%w: the listener has already been served", ErrConflict)
	}
	if err := s.verifyDirectoryLocked(); err != nil {
		return nil, nil, err
	}
	if owned.verify != nil {
		if err := owned.verify(); err != nil {
			return nil, nil, err
		}
	}
	ctx, owned.cancel = context.WithCancel(ctx)
	owned.served = operation.NewCompletion[struct{}]()
	return ctx, owned, nil
}
