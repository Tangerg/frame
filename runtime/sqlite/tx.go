package sqlite

import (
	"context"
	"errors"
	"fmt"

	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/sdk/go"
)

type txKey struct{ database *databaseOwner }

type transaction struct {
	tx       *transactionAccess
	readOnly bool
}

// Executor returns the transaction that ctx carries for this database. Without
// one every statement fails.
func (d Database) Executor(ctx context.Context) Executor {
	if d.databaseOwner == nil {
		return &transactionAccess{}
	}
	if owned, ok := ctx.Value(txKey{database: d.databaseOwner}).(transaction); ok {
		return owned.tx
	}
	return &transactionAccess{}
}

// RunInTx joins the transaction that ctx carries for this database or starts
// one.
func (d Database) RunInTx(ctx context.Context, fn func(context.Context) error) error {
	if d.databaseOwner == nil {
		return errNoDatabase
	}
	if err := frame.ContextError(ctx); err != nil {
		return err
	}
	database := d.databaseOwner
	if owned, ok := ctx.Value(txKey{database: database}).(transaction); ok {
		if err := owned.tx.validate(); err != nil {
			return err
		}
		if owned.readOnly {
			return errors.New("sqlite: RunInTx was called inside RunReadSnapshot, which cannot write")
		}
		return errors.Join(fn(ctx), frame.ContextError(ctx))
	}
	return database.runIndependentTx(ctx, writeTransaction, fn)
}

// RunReadSnapshot reads one consistent state without taking the write lock, or
// joins the transaction that ctx carries. Statements that write fail in read.
func (d Database) RunReadSnapshot(ctx context.Context, read func(context.Context) error) error {
	if d.databaseOwner == nil {
		return errNoDatabase
	}
	if err := frame.ContextError(ctx); err != nil {
		return err
	}
	database := d.databaseOwner
	if owned, ok := ctx.Value(txKey{database: database}).(transaction); ok {
		owned.readOnly = true
		return owned.tx.read(ctx, func(scope *connectionScope) error {
			access := newTransactionAccess(scope, readStatements)
			owned.tx = access
			return access.run(func() error {
				return errors.Join(read(context.WithValue(ctx, txKey{database: database}, owned)), frame.ContextError(ctx))
			})
		})
	}
	return database.runIndependentTx(ctx, readTransaction, read)
}

// RunIndependentTx fails when ctx already carries a transaction for this
// database.
func (d Database) RunIndependentTx(ctx context.Context, fn func(context.Context) error) error {
	if d.databaseOwner == nil {
		return errNoDatabase
	}
	return d.databaseOwner.runIndependentTx(ctx, writeTransaction, fn)
}

func (d *databaseOwner) runIndependentTx(ctx context.Context, mode transactionMode, fn func(context.Context) error) error {
	if err := frame.ContextError(ctx); err != nil {
		return err
	}
	if _, active := ctx.Value(txKey{database: d}).(transaction); active {
		return errors.New("sqlite: RunIndependentTx was called inside a transaction of the same database")
	}
	state, err := d.transact(ctx, mode, func(tx *transactionAccess) error {
		return fn(context.WithValue(ctx, txKey{database: d}, transaction{tx: tx, readOnly: mode == readTransaction}))
	}, d.requireRecovery)
	if state == framehost.CommitIndeterminate {
		go func() { _ = d.close() }()
		return fmt.Errorf("%w: %w", ErrIndeterminate, err)
	}
	return err
}

func concludeCallback(recovered any, err, cleanup error) error {
	if recovered == nil {
		return errors.Join(err, cleanup)
	}
	if cleanup != nil {
		panic(errors.Join(frame.CallbackPanicError("sqlite callback", recovered), cleanup))
	}
	panic(recovered)
}
