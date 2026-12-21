package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"sync"

	"github.com/Tangerg/frame/sdk/go"
	modernc "modernc.org/sqlite"
)

// The authorizer belongs to the physical connection. Overlapping readers share
// its restriction until their last release; settlement seals and joins them
// before restoring transaction control to the original owner.
type connectionScope struct {
	connection  *sql.Conn
	mu          sync.Mutex
	readers     int
	readersDone chan struct{}
	sealed      bool
	writePolicy modernc.AuthorizerFn
}

func newConnectionScope(connection *sql.Conn) *connectionScope {
	return &connectionScope{connection: connection, writePolicy: transactionStatements.authorize}
}

func (s *connectionScope) authorize(policy modernc.AuthorizerFn) error {
	return s.connection.Raw(func(connection any) error {
		return connection.(modernc.AuthorizerRegisterer).RegisterAuthorizer(policy)
	})
}

func (s *connectionScope) enter() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.authorize(s.writePolicy)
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
	close(s.readersDone)
	s.readersDone = nil
	return s.authorize(s.writePolicy)
}

// The child capability is sealed before restoration. Its accepted readers and
// physical cursors must finish while the narrower policy is still installed.
func (s *connectionScope) restrict(policy modernc.AuthorizerFn, apply func() error) (err error) {
	s.mu.Lock()
	if s.sealed || s.readers != 0 {
		s.mu.Unlock()
		return errors.New("sqlite: schema write grant requires an active writer")
	}
	previous := s.writePolicy
	s.writePolicy = policy
	err = s.authorize(policy)
	s.mu.Unlock()
	defer func() { err = concludeCallback(recover(), err, s.restoreWritePolicy(previous)) }()
	if err != nil {
		return err
	}
	return apply()
}

func (s *connectionScope) restoreWritePolicy(previous modernc.AuthorizerFn) error {
	s.awaitReaders()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.writePolicy = previous
	return s.authorize(previous)
}

// seal ends the scope once its readers finish and removes its authorizer, so
// the pooled connection returns without the transaction's restriction.
func (s *connectionScope) seal() error {
	s.mu.Lock()
	s.sealed = true
	s.mu.Unlock()
	s.awaitReaders()
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.authorize(nil)
}

func (s *connectionScope) awaitReaders() {
	s.mu.Lock()
	done := s.readersDone
	s.mu.Unlock()
	if done != nil {
		<-done
	}
}
