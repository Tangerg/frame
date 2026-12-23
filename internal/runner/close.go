package runner

import (
	"cmp"
	"context"
	"errors"
	"runtime"
)

type processCloseState uint8

const (
	processOpen processCloseState = iota
	processCloseRequested
	processJoiningExit
	processWaitUnconfirmed
)

// The Server mutex serializes this original child's close path. A rejected Kill
// does not complete the request; a later close may advance that same OS handle.
func (p *process) requestClose() error {
	switch p.closeState {
	case processWaitUnconfirmed:
		return ErrUnknown
	case processJoiningExit:
		return nil
	case processOpen:
		p.closeState = processCloseRequested
		_ = p.stdin.Close()
	}
	if err := p.kill(); err != nil {
		return err
	}
	p.closeState = processJoiningExit
	return nil
}

func (s *Server) Close() error { return s.CloseContext(context.Background()) }

// CloseContext starts or joins shutdown of the original resources. The context
// belongs to this wait. A later close can retry an unconfirmed release.
func (s *Server) CloseContext(ctx context.Context) error {
	diagnostic, err := s.shutdown.Attempt().Wait(ctx)
	return cmp.Or(err, diagnostic)
}

// release continues the original shutdown from the step that failed. An error
// leaves the release unconfirmed, while a diagnostic describes a finished one.
func (s *Server) release() (diagnostic, err error) {
	defer func() {
		if err != nil {
			// Once every observer left, garbage collection could otherwise close
			// the directory lock before the original exit is recorded.
			go func() { <-s.shutdown.Settled(); runtime.KeepAlive(s) }()
		}
	}()
	if s.lock != nil {
		if s.releaseErr, err = s.releaseAuthority(); err != nil {
			return nil, err
		}
	}
	if s.temporary != nil {
		if err := s.temporary.Remove(); err != nil {
			return nil, errors.Join(s.releaseErr, err)
		}
		s.temporary = nil
	}
	return s.releaseErr, nil
}

func (s *Server) releaseAuthority() (diagnostic, err error) {
	s.mu.Lock()
	joining := make([]<-chan struct{}, 0, len(s.processes))
	// A child waiting for exit cannot withhold another child's stop request.
	for _, child := range s.processes {
		if err := child.requestClose(); err != nil {
			diagnostic = errors.Join(diagnostic, err)
			continue
		}
		joining = append(joining, child.done)
	}
	s.mu.Unlock()
	for _, exited := range joining {
		<-exited
	}
	s.mu.Lock()
	for _, item := range s.journal.Attempts {
		if !item.uncommitted {
			continue
		}
		if err := s.persist(); err != nil {
			s.mu.Unlock()
			return nil, errors.Join(ErrUnknown, diagnostic, err)
		}
		break
	}
	if len(s.processes) != 0 {
		s.mu.Unlock()
		return nil, errors.Join(ErrUnknown, diagnostic)
	}
	listener := s.listener
	if listener != nil {
		diagnostic = errors.Join(diagnostic, listener.close())
	}
	s.mu.Unlock()
	if listener != nil && listener.served != nil {
		_, serveErr := listener.served.Wait(context.Background())
		if s.temporary != nil && !errors.Is(serveErr, context.Canceled) {
			diagnostic = errors.Join(diagnostic, serveErr)
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	diagnostic = errors.Join(diagnostic, s.directory.Close(), s.lock.Close())
	s.lock = nil
	return diagnostic, nil
}
