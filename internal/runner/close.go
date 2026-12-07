package runner

import (
	"context"
	"errors"

	"github.com/Tangerg/frame/sdk/go"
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

type shutdownAttempt struct {
	done  chan struct{}
	err   error
	retry chan *shutdownAttempt
}

// CloseContext starts or joins shutdown of the original resources. The context
// belongs to this wait. A later close can retry a failed release.
func (s *Server) CloseContext(ctx context.Context) error {
	for {
		previous := s.shutdown.Load()
		if previous != nil {
			select {
			case <-previous.done:
				if previous.retry == nil {
					return previous.err
				}
			default:
				return previous.wait(ctx)
			}
		}
		next := &shutdownAttempt{done: make(chan struct{})}
		if s.shutdown.CompareAndSwap(previous, next) {
			if previous == nil {
				go s.closeOriginal(next)
			} else {
				previous.retry <- next
			}
			return next.wait(ctx)
		}
	}
}

func (a *shutdownAttempt) wait(ctx context.Context) error {
	if _, err := frame.AwaitCompletion(ctx, a.done); err != nil {
		return err
	}
	return a.err
}

// The original shutdown keeps the OS handles alive between attempts while an
// exit or its durable record is unconfirmed, even after every observer leaves.
func (s *Server) closeOriginal(attempt *shutdownAttempt) {
	for {
		err, complete := s.advanceClose()
		attempt.err = err
		if !complete {
			attempt.retry = make(chan *shutdownAttempt, 1)
		}
		close(attempt.done)
		if complete {
			return
		}
		attempt = <-attempt.retry
	}
}

func (s *Server) advanceClose() (error, bool) {
	if s.lock != nil {
		err := s.releaseAuthority()
		if s.lock != nil || s.temporary == nil {
			return err, s.lock == nil
		}
		s.temporary.releaseErr = err
	}
	if err := s.temporary.remove(s.config.Directory); err != nil {
		return errors.Join(s.temporary.releaseErr, err), false
	}
	err := s.temporary.releaseErr
	s.temporary = nil
	return err, true
}

func (s *Server) releaseAuthority() error {
	s.mu.Lock()
	joining := make([]<-chan struct{}, 0, len(s.processes))
	var closeErr error
	// A child waiting for exit cannot withhold another child's stop request.
	for _, child := range s.processes {
		if err := child.requestClose(); err != nil {
			closeErr = errors.Join(closeErr, err)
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
			return errors.Join(ErrUnknown, closeErr, err)
		}
		break
	}
	if len(s.processes) != 0 {
		s.mu.Unlock()
		return errors.Join(ErrUnknown, closeErr)
	}
	listener := s.listener
	if listener != nil {
		closeErr = errors.Join(closeErr, listener.close())
	}
	s.mu.Unlock()
	if listener != nil && listener.served != nil {
		<-listener.served
		if s.temporary != nil && !errors.Is(listener.serveErr, context.Canceled) {
			closeErr = errors.Join(closeErr, listener.serveErr)
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	closeErr = errors.Join(closeErr, s.directory.Close(), s.lock.Close())
	s.lock = nil
	return closeErr
}
