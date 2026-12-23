package sqlite

import (
	"context"
	"database/sql"
	"sync"

	"github.com/Tangerg/frame/sdk/go"
	modernc "modernc.org/sqlite"
)

type connectionScope struct {
	connection  *sql.Conn
	mu          sync.Mutex
	readers     int
	readersDone chan struct{}
	sealed      bool
}

func (s *connectionScope) authorize(policy modernc.AuthorizerFn) error {
	return s.connection.Raw(func(connection any) error {
		return connection.(modernc.AuthorizerRegisterer).RegisterAuthorizer(policy)
	})
}

func (s *connectionScope) acquireRead(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sealed {
		return sql.ErrTxDone
	}
	if err := frame.ContextError(ctx); err != nil {
		return err
	}
	if s.readers != 0 {
		s.readers++
		return nil
	}
	if err := s.authorize(readStatements.authorize); err != nil {
		return err
	}
	s.readers = 1
	s.readersDone = make(chan struct{})
	return nil
}

func (s *connectionScope) releaseRead() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.readers--
	if s.readers != 0 {
		return nil
	}
	err := s.authorize(transactionStatements.authorize)
	close(s.readersDone)
	return err
}

func (s *connectionScope) restrict(policy modernc.AuthorizerFn, apply func() error) (err error) {
	defer func() { err = concludeCallback(recover(), err, s.authorize(transactionStatements.authorize)) }()
	if err := s.authorize(policy); err != nil {
		return err
	}
	return apply()
}

func (s *connectionScope) seal() error {
	s.mu.Lock()
	s.sealed = true
	readersDone := s.readersDone
	s.mu.Unlock()
	if readersDone != nil {
		<-readersDone
	}
	return s.authorize(nil)
}
