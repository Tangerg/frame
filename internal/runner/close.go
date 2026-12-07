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

// CloseContext joins the original shutdown. An interrupted wait leaves the
// shutdown in flight once its request has reached the owner.
func (s *Server) CloseContext(ctx context.Context) error {
	s.closeOnce.Do(func() {
		s.mu.Lock()
		s.phase = authorityClosing
		s.mu.Unlock()
		s.closeRequests = make(chan chan error)
		s.closeDone = make(chan struct{})
		go s.closeOriginal()
	})
	result := make(chan error, 1)
	select {
	case <-ctx.Done():
		return s.awaitClosed(ctx)
	case <-s.closeDone:
		return s.closeErr
	case s.closeRequests <- result:
	}
	outcome, err := frame.AwaitCompletion(ctx, result)
	if err != nil {
		return s.awaitClosed(ctx)
	}
	return outcome
}

func (s *Server) awaitClosed(ctx context.Context) error {
	if _, err := frame.AwaitCompletion(ctx, s.closeDone); err != nil {
		return err
	}
	return s.closeErr
}

// This outstanding shutdown keeps the original child handles and directory lock
// alive even if its caller drops the Server after an unconfirmed close.
func (s *Server) closeOriginal() {
	for result := range s.closeRequests {
		err := s.advanceClose()
		if s.lock == nil {
			s.closeErr = err
			close(s.closeDone)
			result <- err
			return
		}
		result <- err
	}
}

func (s *Server) advanceClose() error {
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
	var served <-chan struct{}
	if s.listener != nil {
		closeErr = errors.Join(closeErr, s.listener.close())
		served = s.listener.served
	}
	s.mu.Unlock()
	if served != nil {
		<-served
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	closeErr = errors.Join(closeErr, s.directory.Close(), s.lock.Close())
	s.lock = nil
	return closeErr
}
