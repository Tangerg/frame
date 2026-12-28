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

func (p *process) requestCloseLocked() error {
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

func (s *Server) CloseContext(ctx context.Context) error {
	diagnostic, err := s.shutdown.Attempt().Wait(ctx)
	return cmp.Or(err, diagnostic)
}

func (s *Server) release() (diagnostic, err error) {
	defer func() {
		if err != nil {
			// An unreachable os.File closes itself, which would release the
			// lock early.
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
	for _, child := range s.processes {
		if err := child.requestCloseLocked(); err != nil {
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
		if err := s.persistLocked(); err != nil {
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
		diagnostic = errors.Join(diagnostic, listener.closeLocked())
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
