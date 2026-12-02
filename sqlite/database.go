package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"sync"

	"github.com/Tangerg/frame"
	modernc "modernc.org/sqlite"
)

// Database owns standalone transactions and its physical connections. Its pool
// is private so callers cannot issue statements outside a transaction's lifetime.
type Database struct{ *databaseOwner }

// Valid reports whether the handle names an opened database; the zero Database does not.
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

// openDatabase is the one path to a SQLite pool.
func openDatabase(dsn string) (*sql.DB, error) {
	connector, err := modernc.NewConnector(dsn)
	if err != nil {
		return nil, err
	}
	return sql.OpenDB(connector), nil
}

// memoryDatabase is SQLite's private in-memory database: schema admission
// rehearses statements there, and a durable Store refuses it.
const memoryDatabase = ":memory:"

// close refuses new transactions, joins the admitted ones, and then closes the
// pool and releases the store's authority lock. Every caller observes the
// result of that one shutdown.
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
			d.closeErr = errors.Join(d.closeErr, releaseAuthority(d.lock))
		}
	})
	return d.closeErr
}

func (d *databaseOwner) admitTransaction() error {
	d.lifecycleMu.Lock()
	defer d.lifecycleMu.Unlock()
	if d.closing {
		return errors.Join(frame.ErrClosed, d.failure)
	}
	d.transactions.Add(1)
	return nil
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
		return errors.Join(frame.ErrClosed, d.failure)
	}
	return nil
}

func (d Database) Read(ctx context.Context, query func(Reader) error) error {
	if d.databaseOwner == nil || query == nil {
		return frame.ErrInvalid
	}
	return d.RunReadSnapshot(ctx, func(ctx context.Context) error {
		return query(readAccess{access: d.Executor(ctx)})
	})
}
