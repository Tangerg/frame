package sqlite

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	modernc "modernc.org/sqlite"

	"github.com/Tangerg/frame/internal/testcheck"
)

type cursorFaultRows struct {
	driver.Rows
	beforeNext  func()
	beforeClose func()
}

func (r *cursorFaultRows) Next(values []driver.Value) error {
	if r.beforeNext != nil {
		r.beforeNext()
	}
	return r.Rows.Next(values)
}

func (r *cursorFaultRows) Close() error {
	if r.beforeClose != nil {
		r.beforeClose()
	}
	return r.Rows.Close()
}

func cursorFaultDatabase(t *testing.T, fault transactionFault) Database {
	t.Helper()
	path := filepath.Join(t.TempDir(), "cursors.db")
	seed, err := OpenSchema(t.Context(), path, []string{`CREATE TABLE facts (value TEXT NOT NULL)`})
	testcheck.NoError(t, err)
	testcheck.NoError(t, seed.Close())
	database := Database{databaseOwner: &databaseOwner{db: sql.OpenDB(&faultConnector{driver: &modernc.Driver{}, dsn: storeDataSource(path), fault: fault})}}
	database.db.SetMaxOpenConns(1)
	database.db.SetMaxIdleConns(1)
	t.Cleanup(func() {
		if err := database.Close(); err != nil {
			t.Error(err)
		}
	})
	return database
}

func TestReadSnapshotJoinsOriginalNextAndCloseBeforeRestoringWriter(t *testing.T) {
	const statement = `SELECT 'original cursor'`
	nextEntered, releaseNext := make(chan struct{}), make(chan struct{})
	closeEntered, releaseClose := make(chan struct{}), make(chan struct{})
	unblockNext := sync.OnceFunc(func() { close(releaseNext) })
	unblockClose := sync.OnceFunc(func() { close(releaseClose) })
	var readerEntered, writerRestored atomic.Bool
	database := cursorFaultDatabase(t, transactionFault{
		queryRows: func(_ context.Context, query string, rows driver.Rows) driver.Rows {
			if query != statement {
				return rows
			}
			return &cursorFaultRows{
				Rows:        rows,
				beforeNext:  func() { close(nextEntered); <-releaseNext },
				beforeClose: func() { close(closeEntered); <-releaseClose },
			}
		},
		afterAuthorize: func(authorizer modernc.AuthorizerFn) error {
			if readerEntered.Load() && authorizer != nil && authorizer(modernc.AuthInsert, "", "", "", "") == modernc.AuthorizerOK {
				writerRestored.Store(true)
			}
			return nil
		},
	})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	accessReady := make(chan *transactionAccess, 1)
	nextDone, completed := make(chan bool, 1), make(chan error, 1)
	go func() {
		completed <- database.RunInTx(ctx, func(writer context.Context) error {
			if err := database.RunReadSnapshot(writer, func(reader context.Context) error {
				readerEntered.Store(true)
				access := database.Executor(reader).(*transactionAccess)
				accessReady <- access
				rows, err := access.QueryContext(reader, statement)
				if err != nil {
					return err
				}
				go func() { nextDone <- rows.Next() }()
				<-nextEntered
				return nil
			}); err != nil {
				return err
			}
			_, err := database.Executor(writer).ExecContext(writer, `INSERT INTO facts VALUES('writer resumed')`)
			return err
		})
	}()
	finished := false
	defer func() {
		unblockNext()
		unblockClose()
		if !finished {
			<-completed
		}
	}()
	var access *transactionAccess
	select {
	case access = <-accessReady:
	case err := <-completed:
		finished = true
		t.Fatalf("read callback did not start: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	select {
	case <-access.done:
	case <-ctx.Done():
		t.Fatal("read callback did not seal its query authority")
	}
	if writerRestored.Load() {
		t.Fatal("write authority overtook an executing Next")
	}
	select {
	case err := <-completed:
		finished = true
		t.Fatalf("owner returned before Next exited: %v", err)
	default:
	}
	unblockNext()
	select {
	case <-closeEntered:
	case <-ctx.Done():
		t.Fatal("owner did not join its original cursor close")
	}
	if writerRestored.Load() {
		t.Fatal("write authority overtook the original cursor close")
	}
	unblockClose()
	if err := <-completed; err != nil {
		finished = true
		t.Fatal(err)
	}
	finished = true
	if !<-nextDone || !writerRestored.Load() {
		t.Fatal("joined cursor did not return authority to its original writer")
	}
}
