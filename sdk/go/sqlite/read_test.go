package sqlite_test

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go/sqlite"
)

func TestReadSnapshotClosesItsCursorsBeforeRestoringWriter(t *testing.T) {
	previous := runtime.GOMAXPROCS(1)
	defer runtime.GOMAXPROCS(previous)
	database, _ := readScopeDatabase(t)
	var expiredWriter context.Context
	err := database.RunInTx(t.Context(), func(writer context.Context) error {
		expiredWriter = writer
		var rows *sql.Rows
		var row *sqlite.Row
		var expired context.Context
		if err := database.RunReadSnapshot(writer, func(reader context.Context) error {
			expired = reader
			access := database.Executor(reader)
			var err error
			rows, err = access.QueryContext(reader, `SELECT 'first' UNION ALL SELECT 'second'`)
			if err != nil {
				return err
			}
			row = access.QueryRowContext(reader, `SELECT 'unscanned'`)
			return row.Err()
		}); err != nil {
			return err
		}
		if rows.Next() {
			t.Fatal("cursor continued after its read callback returned")
		}
		var value string
		if err := row.Scan(&value); !errors.Is(err, sql.ErrTxDone) {
			t.Fatalf("single-row cursor survived its callback: value=%q error=%v", value, err)
		}
		testcheck.ErrorIs(t, row.Err(), sql.ErrTxDone, "expired row concealed its original callback lifetime")
		for _, enter := range []func(sqlite.Database, context.Context, func(context.Context) error) error{sqlite.Database.RunReadSnapshot, sqlite.Database.RunInTx} {
			entered := false
			err := enter(database, expired, func(context.Context) error { entered = true; return nil })
			if entered || !errors.Is(err, sql.ErrTxDone) {
				t.Fatalf("expired context issued another callback: entered=%t error=%v", entered, err)
			}
		}
		_, err := database.Executor(writer).ExecContext(writer, `INSERT INTO facts VALUES('original writer')`)
		return err
	})
	testcheck.NoError(t, err)
	testcheck.ErrorIs(t, database.RunInTx(expiredWriter, func(context.Context) error {
		t.Fatal("expired writer context issued another callback")
		return nil
	}), sql.ErrTxDone, "expired writer context")
	var value string
	if err := databaseQuery(database, t.Context(), `SELECT value FROM facts`).Scan(&value); err != nil || value != "original writer" {
		t.Fatalf("cursor cleanup lost its original writer: value=%q error=%v", value, err)
	}
}

func TestRowKeepsSingleRowScanSemantics(t *testing.T) {
	database, _ := readScopeDatabase(t)
	err := database.Read(t.Context(), func(access sqlite.Reader) error {
		t.Run("first result", func(t *testing.T) {
			row := access.QueryRowContext(t.Context(), `SELECT 'first' UNION ALL SELECT 'second'`)
			testcheck.NoError(t, row.Err())
			var value string
			if err := row.Scan(&value); err != nil || value != "first" {
				t.Fatalf("single-row result: value=%q error=%v", value, err)
			}
		})
		t.Run("no result", func(t *testing.T) {
			row := access.QueryRowContext(t.Context(), `SELECT value FROM facts`)
			testcheck.NoError(t, row.Err())
			var value string
			testcheck.ErrorIs(t, row.Scan(&value), sql.ErrNoRows, "empty result")
		})
		t.Run("query error", func(t *testing.T) {
			row := access.QueryRowContext(t.Context(), `SELECT missing FROM facts`)
			original := row.Err()
			var value string
			if original == nil || !errors.Is(row.Scan(&value), original) {
				t.Fatalf("query error was not preserved: %v", original)
			}
		})
		t.Run("conversion error", func(t *testing.T) {
			var value int
			if err := access.QueryRowContext(t.Context(), `SELECT 'text'`).Scan(&value); err == nil {
				t.Fatal("invalid conversion was accepted")
			}
			if err := access.QueryRowContext(t.Context(), `SELECT 7`).Scan(&value); err != nil || value != 7 {
				t.Fatalf("conversion error retained the only connection: value=%d error=%v", value, err)
			}
		})
		t.Run("borrowed bytes", func(t *testing.T) {
			var borrowed sql.RawBytes
			if err := access.QueryRowContext(t.Context(), `SELECT 'text'`).Scan(&borrowed); err == nil {
				t.Fatal("single-row scan returned bytes invalidated by its own cursor closure")
			}
			var owned []byte
			if err := access.QueryRowContext(t.Context(), `SELECT 'text'`).Scan(&owned); err != nil || string(owned) != "text" {
				t.Fatalf("owned bytes: value=%q error=%v", owned, err)
			}
		})
		t.Run("canceled query", func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			row := access.QueryRowContext(ctx, `SELECT 1`)
			var value int
			if !errors.Is(row.Err(), context.Canceled) || !errors.Is(row.Scan(&value), context.Canceled) {
				t.Fatalf("query cancellation was not preserved: %v", row.Err())
			}
		})
		return nil
	})
	testcheck.NoError(t, err)
}

func TestHandledCursorErrorsDoNotBecomeConnectionCleanupFailures(t *testing.T) {
	database, _ := readScopeDatabase(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	err := database.RunInTx(ctx, func(writer context.Context) error {
		if err := database.RunReadSnapshot(writer, func(reader context.Context) error {
			rows, err := database.Executor(reader).QueryContext(reader, `SELECT 1 UNION ALL SELECT abs(-9223372036854775808)`)
			if err != nil {
				return err
			}
			defer rows.Close()
			if !rows.Next() || rows.Next() || rows.Err() == nil {
				t.Fatalf("query did not reach its deliberate iteration failure: %v", rows.Err())
			}
			return nil
		}); err != nil {
			return err
		}
		if err := database.RunReadSnapshot(writer, func(reader context.Context) error {
			query, cancel := context.WithCancel(reader)
			defer cancel()
			rows, err := database.Executor(reader).QueryContext(query, `SELECT 1`)
			if err != nil {
				return err
			}
			cancel()
			for rows.Err() == nil && ctx.Err() == nil {
				runtime.Gosched()
			}
			if !errors.Is(rows.Err(), context.Canceled) {
				t.Fatalf("query did not expose its original cancellation: %v", rows.Err())
			}
			return nil
		}); err != nil {
			return err
		}
		_, err := database.Executor(writer).ExecContext(writer, `INSERT INTO facts VALUES('handled cursor errors')`)
		return err
	})
	testcheck.NoError(t, err)
	var count int
	if err := databaseQuery(database, ctx, `SELECT count(*) FROM facts`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("handled statement errors poisoned the original writer: count=%d error=%v", count, err)
	}
}

func TestTransactionsRefuseAnUninitializedDatabase(t *testing.T) {
	database := sqlite.Database{}
	for _, test := range []struct {
		name  string
		enter func(sqlite.Database, context.Context, func(context.Context) error) error
	}{
		{name: "write", enter: sqlite.Database.RunInTx},
		{name: "independent", enter: sqlite.Database.RunIndependentTx},
		{name: "read", enter: sqlite.Database.RunReadSnapshot},
	} {
		t.Run(test.name, func(t *testing.T) {
			entered := false
			err := test.enter(database, t.Context(), func(context.Context) error { entered = true; return nil })
			if err == nil || entered {
				t.Fatalf("transaction admitted a connection without original cursor evidence: entered=%t error=%v", entered, err)
			}
		})
	}
}

func readScopeDatabase(t *testing.T) (sqlite.Database, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "read-scopes.db")
	database, err := sqlite.OpenSchema(t.Context(), path, []string{`CREATE TABLE facts (value TEXT NOT NULL)`})
	testcheck.NoError(t, err)
	t.Cleanup(func() { testcheck.Check(t, database.Close()) })
	return database, path
}

func TestOverlappingReadScopesKeepTheirOriginalConnectionReadOnly(t *testing.T) {
	for _, nested := range []bool{false, true} {
		name := "siblings"
		if nested {
			name = "nested-reader-outlives-parent"
		}
		t.Run(name, func(t *testing.T) {
			database, _ := readScopeDatabase(t)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			var writeFailure error
			err := database.RunInTx(ctx, func(writer context.Context) error {
				firstContext := make(chan context.Context, 1)
				firstDone, secondDone := make(chan error, 1), make(chan error, 1)
				releaseFirst, firstReleased := make(chan struct{}), make(chan struct{})
				allowFirstReturn := sync.OnceFunc(func() { close(releaseFirst) })
				allowSecondContinue := sync.OnceFunc(func() { close(firstReleased) })
				defer allowFirstReturn()
				defer allowSecondContinue()
				secondEntered := make(chan struct{})
				go func() {
					firstDone <- database.RunReadSnapshot(writer, func(read context.Context) error {
						firstContext <- read
						select {
						case <-releaseFirst:
							return nil
						case <-ctx.Done():
							return ctx.Err()
						}
					})
				}()
				var parent context.Context
				select {
				case parent = <-firstContext:
				case err := <-firstDone:
					return errors.Join(errors.New("first read scope was not admitted"), err)
				case <-ctx.Done():
					return ctx.Err()
				}
				if !nested {
					parent = writer
				}
				go func() {
					secondDone <- database.RunReadSnapshot(parent, func(read context.Context) error {
						close(secondEntered)
						select {
						case <-firstReleased:
						case <-ctx.Done():
							return ctx.Err()
						}
						_, writeFailure = database.Executor(read).ExecContext(read, `INSERT INTO facts VALUES('read scope must not write')`)
						return nil
					})
				}()
				select {
				case <-secondEntered:
				case err := <-secondDone:
					return errors.Join(errors.New("second read scope was not admitted"), err)
				case <-ctx.Done():
					return errors.New("read scope blocked another reader or deadlocked a nested scope")
				}
				allowFirstReturn()
				firstErr := <-firstDone
				allowSecondContinue()
				if err := errors.Join(firstErr, <-secondDone); err != nil {
					return err
				}
				_, err := database.Executor(writer).ExecContext(writer, `INSERT INTO facts VALUES('original writer')`)
				return err
			})
			testcheck.NoError(t, err)
			if writeFailure == nil {
				t.Fatal("an earlier scope restored write mode while another reader was still admitted")
			}
			var count int
			if err := databaseQuery(database, ctx, `SELECT count(*) FROM facts`).Scan(&count); err != nil || count != 1 {
				t.Fatalf("read scopes changed the original writer's facts: count=%d error=%v", count, err)
			}
		})
	}
}

func TestTransactionSealsAndJoinsAcceptedReadScopesBeforeCommit(t *testing.T) {
	database, path := readScopeDatabase(t)
	observer, err := sql.Open("sqlite", path)
	testcheck.NoError(t, err)
	defer observer.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	entered := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	ownerReturned := make(chan struct{})
	defer func() { unblock(); <-ownerReturned }()
	originalContext := make(chan context.Context, 1)
	readDone, committed := make(chan error, 1), make(chan error, 1)
	go func() {
		defer close(ownerReturned)
		committed <- database.RunInTx(ctx, func(writer context.Context) error {
			originalContext <- writer
			if _, err := database.Executor(writer).ExecContext(writer, `INSERT INTO facts VALUES('pending commit')`); err != nil {
				return err
			}
			go func() {
				readDone <- database.RunReadSnapshot(writer, func(context.Context) error {
					close(entered)
					<-release
					return nil
				})
			}()
			select {
			case <-entered:
				return nil
			case err := <-readDone:
				return errors.Join(errors.New("read scope was not admitted"), err)
			case <-ctx.Done():
				return ctx.Err()
			}
		})
	}()
	var original context.Context
	select {
	case original = <-originalContext:
	case <-ownerReturned:
		t.Fatalf("transaction did not start: %v", <-committed)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	select {
	case <-entered:
	case <-ownerReturned:
		t.Fatalf("read scope did not start: %v", <-committed)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	for {
		err := database.RunReadSnapshot(original, func(context.Context) error { return nil })
		if errors.Is(err, sql.ErrTxDone) {
			break
		}
		if err != nil {
			t.Fatalf("read admission did not seal: %v", err)
		}
		if err := ctx.Err(); err != nil {
			t.Fatalf("transaction did not seal its read scopes: %v", err)
		}
		runtime.Gosched()
	}
	select {
	case err := <-committed:
		t.Fatalf("transaction returned while its accepted reader remained active: %v", err)
	default:
	}
	var visible int
	if err := observer.QueryRowContext(ctx, `SELECT count(*) FROM facts`).Scan(&visible); err != nil || visible != 0 {
		t.Fatalf("original COMMIT overtook its accepted read scope: count=%d error=%v", visible, err)
	}
	unblock()
	testcheck.NoError(t, <-readDone)
	testcheck.NoError(t, <-committed)
	if err := observer.QueryRowContext(ctx, `SELECT count(*) FROM facts`).Scan(&visible); err != nil || visible != 1 {
		t.Fatalf("joined reader lost its original commit: count=%d error=%v", visible, err)
	}
	testcheck.ErrorIs(t, database.RunReadSnapshot(original, func(context.Context) error {
		t.Fatal("closed transaction admitted a new read scope")
		return nil
	}), sql.ErrTxDone, "closed read admission")
}

func TestTransactionsKeepIndependentDatabaseOwners(t *testing.T) {
	schema := []string{`CREATE TABLE IF NOT EXISTS facts (value TEXT NOT NULL)`}
	first, err := sqlite.OpenSchema(t.Context(), filepath.Join(t.TempDir(), "first.db"), schema)
	testcheck.NoError(t, err)
	defer first.Close()
	second, err := sqlite.OpenSchema(t.Context(), filepath.Join(t.TempDir(), "second.db"), schema)
	testcheck.NoError(t, err)
	defer second.Close()
	failure := errors.New("first owner refused")
	err = first.RunInTx(t.Context(), func(ctx context.Context) error {
		if _, err := first.Executor(ctx).ExecContext(ctx, `INSERT INTO facts VALUES ('first')`); err != nil {
			return err
		}
		if err := second.RunInTx(ctx, func(ctx context.Context) error {
			_, err := second.Executor(ctx).ExecContext(ctx, `INSERT INTO facts VALUES ('second')`)
			return err
		}); err != nil {
			return err
		}
		return failure
	})
	if !errors.Is(err, failure) {
		t.Fatal(err)
	}
	var firstCount, secondCount int
	testcheck.NoError(t, databaseQuery(first, t.Context(), `SELECT count(*) FROM facts`).Scan(&firstCount))
	testcheck.NoError(t, databaseQuery(second, t.Context(), `SELECT count(*) FROM facts`).Scan(&secondCount))
	if firstCount != 0 || secondCount != 1 {
		t.Fatalf("database owners were conflated: first=%d second=%d", firstCount, secondCount)
	}
}

func TestIndependentTransactionRefusesItsOwnActiveDatabase(t *testing.T) {
	db, err := sqlite.OpenSchema(t.Context(), filepath.Join(t.TempDir(), "private.db"), []string{`CREATE TABLE IF NOT EXISTS facts (value TEXT NOT NULL)`})
	testcheck.NoError(t, err)
	defer db.Close()
	testcheck.NoError(t, db.RunInTx(t.Context(), func(ctx context.Context) error {
		if err := db.RunIndependentTx(ctx, func(context.Context) error { t.Fatal("independent transaction entered its active owner"); return nil }); err == nil {
			t.Fatal("recursive independent transaction was accepted")
		}
		return nil
	}))
}

func TestReadSnapshotJoinsItsOwnerButCannotPromoteToAWriteSet(t *testing.T) {
	db, err := sqlite.OpenSchema(t.Context(), filepath.Join(t.TempDir(), "snapshot.db"), []string{`CREATE TABLE IF NOT EXISTS facts (value TEXT NOT NULL)`})
	testcheck.NoError(t, err)
	defer db.Close()
	testcheck.NoError(t, db.RunInTx(t.Context(), func(ctx context.Context) error {
		if _, err := db.Executor(ctx).ExecContext(ctx, `INSERT INTO facts VALUES ('owned')`); err != nil {
			return err
		}
		return db.RunReadSnapshot(ctx, func(ctx context.Context) error {
			if _, err := db.Executor(ctx).ExecContext(ctx, `DELETE FROM facts`); err == nil {
				t.Fatal("nested read scope modified the enclosing writer")
			}
			var value string
			if err := db.Executor(ctx).QueryRowContext(ctx, `SELECT value FROM facts`).Scan(&value); err != nil {
				return err
			}
			if value != "owned" {
				t.Fatalf("nested snapshot lost its uncommitted owner value: %q", value)
			}
			return nil
		})
	}))
	testcheck.NoError(t, db.RunReadSnapshot(t.Context(), func(ctx context.Context) error {
		return db.RunReadSnapshot(ctx, func(ctx context.Context) error {
			if _, err := db.Executor(ctx).ExecContext(ctx, `INSERT INTO facts VALUES ('forbidden')`); err == nil {
				t.Fatal("SQLite executed a write in a read-only snapshot")
			}
			if err := db.RunInTx(ctx, func(context.Context) error { t.Fatal("read snapshot entered a mutation"); return nil }); err == nil {
				t.Fatal("read snapshot accepted a write-set")
			}
			return nil
		})
	}))
}

func TestRunInTxCancellationDoesNotDependOnNesting(t *testing.T) {
	callbackFailure := errors.New("callback failed")
	for _, test := range []struct {
		name        string
		nested      bool
		callbackErr error
	}{
		{name: "independent success"},
		{name: "nested success", nested: true},
		{name: "independent failure", callbackErr: callbackFailure},
		{name: "nested failure", nested: true, callbackErr: callbackFailure},
	} {
		t.Run(test.name, func(t *testing.T) {
			database, err := sqlite.OpenSchema(t.Context(), filepath.Join(t.TempDir(), "owner.db"), []string{`CREATE TABLE entries (id INTEGER)`})
			testcheck.NoError(t, err)
			defer database.Close()
			cause := errors.New("operation canceled")
			run := func(parent context.Context) error {
				ctx, cancel := context.WithCancelCause(parent)
				defer cancel(nil)
				return database.RunInTx(ctx, func(ctx context.Context) error {
					if _, err := database.Executor(ctx).ExecContext(ctx, `INSERT INTO entries VALUES (1)`); err != nil {
						return err
					}
					cancel(cause)
					return test.callbackErr
				})
			}
			if test.nested {
				err = database.RunInTx(t.Context(), run)
			} else {
				err = run(t.Context())
			}
			if !errors.Is(err, context.Canceled) || !errors.Is(err, cause) || test.callbackErr != nil && !errors.Is(err, test.callbackErr) {
				t.Fatalf("transaction lost its completion causes: %v", err)
			}
			var count int
			testcheck.NoError(t, database.Read(t.Context(), func(reader sqlite.Reader) error {
				return reader.QueryRowContext(t.Context(), `SELECT count(*) FROM entries`).Scan(&count)
			}))
			if count != 0 {
				t.Fatalf("canceled transaction committed %d rows", count)
			}
		})
	}
}
