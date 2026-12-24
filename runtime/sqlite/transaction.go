package sqlite

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"slices"

	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/sdk/go"
	modernc "modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

type transactionMode uint8

const (
	writeTransaction transactionMode = iota
	readTransaction
)

type transactionPhase uint8

const (
	transactionBeginning transactionPhase = iota
	transactionActive
	transactionCommitting
	transactionSettled
)

// A transaction that reads first can fail at once when it later wants to write,
// so a write transaction takes the lock at its start.
func (m transactionMode) beginStatement() string {
	if m == readTransaction {
		return "BEGIN"
	}
	return "BEGIN IMMEDIATE"
}

func settleFailedTransaction(connection *sql.Conn, phase transactionPhase, err error, unresolvedCommit func(error)) (framehost.CommitState, error) {
	if phase == transactionBeginning {
		discardConnection(connection)
		return framehost.NotCommitted, nil
	}
	_, rollbackErr := connection.ExecContext(context.Background(), `ROLLBACK`)
	if rollbackErr == nil {
		return framehost.NotCommitted, nil
	}
	state := framehost.NotCommitted
	if phase == transactionCommitting {
		state = framehost.CommitIndeterminate
		if unresolvedCommit != nil {
			unresolvedCommit(errors.Join(err, rollbackErr))
		}
	}
	discardConnection(connection)
	return state, rollbackErr
}

// database/sql closes a connection whose Raw callback returns ErrBadConn.
func discardConnection(connection *sql.Conn) {
	_ = connection.Raw(func(any) error { return driver.ErrBadConn })
}

func (d *databaseOwner) transaction(ctx context.Context, apply func(*transactionAccess) error) error {
	_, err := d.transact(ctx, writeTransaction, apply, nil)
	return err
}

func (d *databaseOwner) transact(ctx context.Context, mode transactionMode, apply func(*transactionAccess) error, unresolvedCommit func(error)) (state framehost.CommitState, err error) {
	if err := frame.ContextError(ctx); err != nil {
		return framehost.NotCommitted, err
	}
	if err := d.admitTransaction(); err != nil {
		return framehost.NotCommitted, err
	}
	defer d.transactions.Done()
	defer func() {
		if databaseCorrupt(err) {
			d.requireRecovery(err)
		}
	}()
	connection, err := d.db.Conn(ctx)
	if err != nil {
		return framehost.NotCommitted, err
	}
	defer func() {
		if closeErr := connection.Close(); !errors.Is(closeErr, sql.ErrConnDone) {
			err = errors.Join(err, closeErr)
		}
	}()
	if err := d.transactionFailure(); err != nil {
		return framehost.NotCommitted, err
	}
	phase := transactionBeginning
	defer func() {
		if phase == transactionSettled {
			return
		}
		recovered := recover()
		err = errors.Join(err, frame.ContextError(ctx))
		var settleErr error
		state, settleErr = settleFailedTransaction(connection, phase, err, unresolvedCommit)
		err = concludeCallback(recovered, err, settleErr)
	}()
	if _, err := connection.ExecContext(ctx, mode.beginStatement()); err != nil {
		return framehost.NotCommitted, err
	}
	phase = transactionActive
	if err := runScoped(ctx, connection, mode, apply); err != nil {
		return framehost.NotCommitted, err
	}
	if err := frame.ContextError(ctx); err != nil {
		return framehost.NotCommitted, err
	}
	phase = transactionCommitting
	if _, err := connection.ExecContext(context.Background(), `COMMIT`); err != nil {
		return framehost.NotCommitted, err
	}
	phase = transactionSettled
	return framehost.Committed, nil
}

func runScoped(ctx context.Context, connection *sql.Conn, mode transactionMode, apply func(*transactionAccess) error) (err error) {
	scope := &connectionScope{connection: connection}
	defer func() { err = concludeCallback(recover(), err, scope.seal()) }()
	if err := scope.authorize(transactionStatements); err != nil {
		return err
	}
	run := func(access *transactionAccess) error { return access.run(func() error { return apply(access) }) }
	if mode == readTransaction {
		access := newTransactionAccess(scope, readStatements)
		return access.read(ctx, func(*connectionScope) error { return run(access) })
	}
	return run(newTransactionAccess(scope, transactionStatements))
}

const primaryResultMask = 0xff

func databaseBusy(err error) bool {
	failure, ok := errors.AsType[*modernc.Error](err)
	return ok && failure.Code()&primaryResultMask == sqlite3.SQLITE_BUSY
}

func databaseCorrupt(err error) bool {
	switch failure := err.(type) {
	case interface{ Unwrap() []error }:
		return slices.ContainsFunc(failure.Unwrap(), databaseCorrupt)
	case interface{ Unwrap() error }:
		return databaseCorrupt(failure.Unwrap())
	}
	failure, ok := errors.AsType[*modernc.Error](err)
	if !ok {
		return false
	}
	if failure.Code() == sqlite3.SQLITE_IOERR_CORRUPTFS {
		return true
	}
	switch failure.Code() & primaryResultMask {
	case sqlite3.SQLITE_CORRUPT, sqlite3.SQLITE_NOTADB:
		return true
	default:
		return false
	}
}
