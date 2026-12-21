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

// The connection stays exclusively owned until COMMIT or rollback has settled.
// Cancellation never abandons a transaction that can commit after admission opens.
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

// beginStatement takes the write lock up front for a write transaction, so
// it can never fail to upgrade after reading.
func (m transactionMode) beginStatement() string {
	if m == readTransaction {
		return "BEGIN"
	}
	return "BEGIN IMMEDIATE"
}

// settleFailedTransaction concludes a transaction that did not commit. A failed
// BEGIN acknowledgement cannot prove whether a transaction exists, and a failed
// ROLLBACK leaves one open, so in both cases the physical connection is
// discarded instead of returning to the pool. A COMMIT that failed and also
// cannot roll back has an indeterminate outcome.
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
	// The fence precedes the release so a queued transaction that receives the
	// pool slot cannot act on an unknown commit.
	if phase == transactionCommitting {
		state = framehost.CommitIndeterminate
		if unresolvedCommit != nil {
			unresolvedCommit(errors.Join(err, rollbackErr))
		}
	}
	discardConnection(connection)
	return state, rollbackErr
}

// discardConnection makes database/sql close the physical connection when it is
// released instead of reusing it.
func discardConnection(connection *sql.Conn) {
	_ = connection.Raw(func(any) error { return driver.ErrBadConn })
}

func (d *databaseOwner) transaction(ctx context.Context, apply func(Executor) error) error {
	_, err := d.transact(ctx, writeTransaction, apply, nil)
	return err
}

func (d *databaseOwner) transact(ctx context.Context, mode transactionMode, apply func(Executor) error, unresolvedCommit func(error)) (state framehost.CommitState, err error) {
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
	// A queued transaction may have been admitted before the original failed.
	// Normal Close joins that work; a recovery barrier refuses its callback.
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
	if err := beginTransaction(ctx, connection, mode); err != nil {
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

// runScoped hands apply the transaction's scoped executor and removes that
// scope's authority before the transaction concludes, including on panic.
func runScoped(ctx context.Context, connection *sql.Conn, mode transactionMode, apply func(Executor) error) (err error) {
	scope := newConnectionScope(connection)
	defer func() { err = concludeCallback(recover(), err, scope.seal()) }()
	if err := scope.enter(); err != nil {
		return err
	}
	access := newTransactionAccess(scope)
	body := func() error { return access.run(func() error { return apply(access) }) }
	if mode == readTransaction {
		return access.read(ctx, func(*connectionScope) error { return body() })
	}
	return body()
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
