package sqlite

import (
	"context"
	"database/sql"
	"sync"

	modernc "modernc.org/sqlite"
)

// A Close error repeats the statement's last evaluation error; finalize has
// still released the cursor, so only the statement error matters to callers.
type ownedCursor struct {
	rows   *sql.Rows
	cancel context.CancelFunc
}

func (c *ownedCursor) close() {
	_ = c.rows.Close()
	c.cancel()
}

// A callback receives authority over this connection for its original transaction
// only. In particular a *sql.DB cannot stand in for an already admitted write-set.
type transactionAccess struct {
	mu      sync.RWMutex
	scope   *connectionScope
	cursors []*ownedCursor
	done    chan struct{}
}

func newTransactionAccess(scope *connectionScope) *transactionAccess {
	return &transactionAccess{scope: scope, done: make(chan struct{})}
}

func (a *transactionAccess) run(apply func() error) error {
	defer a.seal()
	return apply()
}

func (a *transactionAccess) seal() {
	a.mu.Lock()
	a.scope = nil
	close(a.done)
	cursors := a.cursors
	a.cursors = nil
	a.mu.Unlock()
	// Modernc does not observe query cancellation during Rows.Next. Close
	// joins that original call before its connection regains broader authority.
	for _, cursor := range cursors {
		cursor.close()
	}
}

func (a *transactionAccess) validate() error {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.scope == nil {
		return sql.ErrTxDone
	}
	return nil
}

func (a *transactionAccess) withPolicy(policy modernc.AuthorizerFn, apply func(Executor) error) error {
	a.mu.RLock()
	defer a.mu.RUnlock()
	scope := a.scope
	if scope == nil {
		return sql.ErrTxDone
	}
	return scope.restrict(policy, func() error {
		child := newTransactionAccess(scope)
		return child.run(func() error { return apply(child) })
	})
}

func (a *transactionAccess) read(ctx context.Context, read func(*connectionScope) error) (err error) {
	// A child joins the original connection before its parent can return the grant.
	a.mu.RLock()
	scope := a.scope
	if scope == nil {
		err = sql.ErrTxDone
	} else {
		err = scope.acquireRead(ctx)
	}
	a.mu.RUnlock()
	if err != nil {
		return err
	}
	defer func() { err = concludeCallback(recover(), err, scope.releaseRead()) }()
	return read(scope)
}

func (a *transactionAccess) ExecContext(ctx context.Context, statement string, args ...any) (sql.Result, error) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.scope == nil {
		return nil, sql.ErrTxDone
	}
	return a.scope.connection.ExecContext(ctx, statement, args...)
}

func (a *transactionAccess) QueryContext(ctx context.Context, statement string, args ...any) (*sql.Rows, error) {
	cursor, err := a.query(ctx, statement, args...)
	if err != nil {
		return nil, err
	}
	return cursor.rows, nil
}

func (a *transactionAccess) query(ctx context.Context, statement string, args ...any) (*ownedCursor, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.scope == nil {
		return nil, sql.ErrTxDone
	}
	child, cancel := context.WithCancel(ctx)
	rows, err := a.scope.connection.QueryContext(child, statement, args...)
	if err != nil {
		cancel()
		return nil, err
	}
	cursor := &ownedCursor{rows: rows, cancel: cancel}
	a.cursors = append(a.cursors, cursor)
	return cursor, nil
}

func (a *transactionAccess) QueryRowContext(ctx context.Context, statement string, args ...any) *Row {
	cursor, err := a.query(ctx, statement, args...)
	return &Row{cursor: cursor, err: err, scopeDone: a.done}
}

// The narrow view excludes write and pool-lifetime authority even through a type
// assertion. The connection authorizer also rejects writes expressed as queries.
type readAccess struct{ access Reader }

func (r readAccess) QueryContext(ctx context.Context, statement string, args ...any) (*sql.Rows, error) {
	return r.access.QueryContext(ctx, statement, args...)
}

func (r readAccess) QueryRowContext(ctx context.Context, statement string, args ...any) *Row {
	return r.access.QueryRowContext(ctx, statement, args...)
}
