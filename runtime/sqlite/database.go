package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"sync"

	"github.com/Tangerg/frame/sdk/go"
	modernc "modernc.org/sqlite"
)

// Database runs transactions on connections of its own. The pool is not
// exposed, so no statement runs outside a transaction.
type Database struct{ *databaseOwner }

func (d Database) Valid() bool { return d.databaseOwner != nil }

func (d Database) Close() error {
	if !d.Valid() {
		return nil
	}
	return d.close()
}

func (s Store) Close() error {
	if !s.Valid() {
		return nil
	}
	return s.close()
}

type databaseOwner struct {
	db           *sql.DB
	lock         *os.File
	onFailure    func(error)
	lifecycleMu  sync.Mutex
	transactions sync.WaitGroup
	closing      bool
	failure      error
	closeOnce    sync.Once
	closeErr     error
}

func openDatabase(dsn string) (*sql.DB, error) {
	connector, err := modernc.NewConnector(dsn)
	if err != nil {
		return nil, err
	}
	return sql.OpenDB(connector), nil
}

const memoryDatabase = ":memory:"

func (d *databaseOwner) close() error {
	d.closeOnce.Do(func() {
		d.lifecycleMu.Lock()
		d.closing = true
		d.lifecycleMu.Unlock()
		d.transactions.Wait()
		if d.db != nil {
			d.closeErr = d.db.Close()
		}
		if d.lock != nil {
			d.closeErr = errors.Join(d.closeErr, d.lock.Close())
		}
	})
	return d.closeErr
}

func (d *databaseOwner) admitTransaction() error {
	d.lifecycleMu.Lock()
	defer d.lifecycleMu.Unlock()
	if d.closing {
		return d.closedErrorLocked()
	}
	d.transactions.Add(1)
	return nil
}

func (d *databaseOwner) closedErrorLocked() error {
	if d.failure == nil {
		return fmt.Errorf("%w: the SQLite database", frame.ErrClosed)
	}
	return fmt.Errorf("%w: the SQLite database, after a failure: %w", frame.ErrClosed, d.failure)
}

func (d *databaseOwner) requireRecovery(cause error) {
	d.lifecycleMu.Lock()
	d.closing = true
	if d.failure == nil {
		d.failure = cause
	}
	d.lifecycleMu.Unlock()
	if d.onFailure != nil {
		d.onFailure(cause)
	}
}

func (d *databaseOwner) transactionFailure() error {
	d.lifecycleMu.Lock()
	defer d.lifecycleMu.Unlock()
	if d.failure != nil {
		return d.closedErrorLocked()
	}
	return nil
}

var errNoDatabase = fmt.Errorf("%w: the Database is empty", frame.ErrInvalid)

func (d Database) Read(ctx context.Context, query func(Reader) error) error {
	if d.databaseOwner == nil {
		return errNoDatabase
	}
	return d.RunReadSnapshot(ctx, func(ctx context.Context) error {
		return query(readAccess{access: d.Executor(ctx)})
	})
}
