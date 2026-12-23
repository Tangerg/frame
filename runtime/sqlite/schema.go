package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"time"

	"github.com/Tangerg/frame/sdk/go"
)

var errIncompatibleSchema = errors.New("sqlite: incompatible database schema; open a fresh data directory")

const (
	busyTimeout      = 5 * time.Second
	walRetryInterval = time.Millisecond
)

func OpenSchema(ctx context.Context, path string, statements []string) (_ Database, err error) {
	dsn := fmt.Sprintf(
		"file:%s?_pragma=foreign_keys(ON)&_pragma=busy_timeout(%d)",
		url.PathEscape(filepath.ToSlash(path)), busyTimeout/time.Millisecond,
	)
	db, err := openDatabase(dsn)
	if err != nil {
		return Database{}, fmt.Errorf("sqlite: open %q: %w", path, err)
	}
	db.SetMaxOpenConns(1)
	database := Database{databaseOwner: &databaseOwner{db: db}}
	defer func() {
		if err != nil {
			err = errors.Join(err, database.Close())
		}
	}()

	if path != memoryDatabase {
		if err := admitWAL(ctx, db); err != nil {
			return Database{}, errors.Join(fmt.Errorf("sqlite: admit wal: %w", err), frame.ContextError(ctx))
		}
	}
	if err := database.installSchema(ctx, statements); err != nil {
		return Database{}, err
	}
	return database, nil
}

// SQLite does not wait for another writer when this statement leaves rollback
// journaling. It fails at once, whatever busy_timeout says.
func admitWAL(ctx context.Context, db *sql.DB) error {
	limit := time.After(busyTimeout)
	for {
		err := requestWAL(ctx, db)
		if !databaseBusy(err) {
			return err
		}
		select {
		case <-ctx.Done():
			return frame.ContextError(ctx)
		case <-limit:
			return err
		case <-time.After(walRetryInterval):
		}
	}
}

func requestWAL(ctx context.Context, db *sql.DB) error {
	var mode string
	if err := db.QueryRowContext(ctx, `PRAGMA journal_mode=WAL`).Scan(&mode); err != nil {
		return err
	}
	if mode != walJournalMode {
		return fmt.Errorf("journal mode is %q, require wal", mode)
	}
	return nil
}

func (d Database) installSchema(ctx context.Context, stmts []string) error {
	expected, err := schemaShape(ctx, stmts)
	if err != nil {
		return fmt.Errorf("sqlite: declared schema: %w", err)
	}
	inspect := func(ctx context.Context, tx Executor) (bool, error) {
		shape, err := readSchemaShape(ctx, tx)
		if err != nil {
			return false, err
		}
		if shape.IsZero() {
			return false, nil
		}
		if shape != expected {
			return false, errIncompatibleSchema
		}
		return true, nil
	}
	var current bool
	err = d.databaseOwner.runIndependentTx(ctx, readTransaction, func(ctx context.Context) error {
		var err error
		current, err = inspect(ctx, d.Executor(ctx))
		return err
	})
	if err != nil {
		return fmt.Errorf("sqlite: inspect current schema: %w", err)
	}
	if current {
		return nil
	}
	return d.RunIndependentTx(ctx, func(ctx context.Context) error {
		tx := d.Executor(ctx)
		current, err := inspect(ctx, tx)
		if err != nil || current {
			return err
		}
		for _, stmt := range stmts {
			if _, err := tx.ExecContext(ctx, stmt); err != nil {
				return fmt.Errorf("sqlite: install current schema: %w", err)
			}
		}
		return nil
	})
}
