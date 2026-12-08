package sqlite

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
	modernc "modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

// The Store keeps its original authority and gate. Only the database/sql
// connection boundary is decorated; every successful SQL statement still runs
// against the real SQLite file, including commits whose acknowledgement is lost.
type transactionFault struct {
	opened          func()
	beforeExec      func(string) error
	afterExec       func(string) error
	beforeAuthorize func(modernc.AuthorizerFn) error
	afterAuthorize  func(modernc.AuthorizerFn) error
	queryRows       func(context.Context, string, driver.Rows) driver.Rows
	beforeClose     func() error
	afterClose      func()
}

func (c *faultConnection) RegisterAuthorizer(authorizer modernc.AuthorizerFn) error {
	if c.fault.beforeAuthorize != nil {
		if err := c.fault.beforeAuthorize(authorizer); err != nil {
			return err
		}
	}
	if err := c.sqliteConnection.RegisterAuthorizer(authorizer); err != nil {
		return err
	}
	if c.fault.afterAuthorize != nil {
		return c.fault.afterAuthorize(authorizer)
	}
	return nil
}

// sqliteConnection is every driver capability the database/sql pool and the
// Store's statement policy use on a modernc connection.
type sqliteConnection interface {
	driver.Conn
	driver.ConnBeginTx
	driver.ConnPrepareContext
	driver.ExecerContext
	driver.QueryerContext
	driver.Pinger
	driver.SessionResetter
	driver.Validator
	modernc.AuthorizerRegisterer
}

type faultConnector struct {
	driver *modernc.Driver
	dsn    string
	fault  transactionFault
}

func (c *faultConnector) Connect(context.Context) (driver.Conn, error) {
	connection, err := c.driver.Open(c.dsn)
	if err != nil {
		return nil, err
	}
	if c.fault.opened != nil {
		c.fault.opened()
	}
	return &faultConnection{sqliteConnection: connection.(sqliteConnection), fault: c.fault}, nil
}

func (c *faultConnector) Driver() driver.Driver { return c.driver }

type faultConnection struct {
	sqliteConnection
	fault  transactionFault
	closed bool
}

func (c *faultConnection) ExecContext(ctx context.Context, query string, arguments []driver.NamedValue) (driver.Result, error) {
	if c.fault.beforeExec != nil {
		if err := c.fault.beforeExec(query); err != nil {
			return nil, err
		}
	}
	result, err := c.sqliteConnection.ExecContext(ctx, query, arguments)
	if err == nil && c.fault.afterExec != nil {
		err = c.fault.afterExec(query)
	}
	return result, err
}

func (c *faultConnection) QueryContext(ctx context.Context, query string, arguments []driver.NamedValue) (driver.Rows, error) {
	rows, err := c.sqliteConnection.QueryContext(ctx, query, arguments)
	if err == nil && c.fault.queryRows != nil {
		rows = c.fault.queryRows(ctx, query, rows)
	}
	return rows, err
}

func (c *faultConnection) Close() error {
	if c.closed {
		return nil
	}
	if c.fault.beforeClose != nil {
		if err := c.fault.beforeClose(); err != nil {
			return err
		}
	}
	if err := c.sqliteConnection.Close(); err != nil {
		return err
	}
	c.closed = true
	if c.fault.afterClose != nil {
		c.fault.afterClose()
	}
	return nil
}

func installTransactionFault(t *testing.T, store Store, fault transactionFault) string {
	t.Helper()
	var sequence int
	var name, path string
	testcheck.NoError(t, store.db.QueryRow(`PRAGMA database_list`).Scan(&sequence, &name, &path))
	testcheck.NoError(t, store.db.Close())
	store.db = sql.OpenDB(&faultConnector{driver: &modernc.Driver{}, dsn: storeDataSource(path), fault: fault})
	store.db.SetMaxOpenConns(1)
	store.db.SetMaxIdleConns(1)
	testcheck.NoError(t, store.db.PingContext(t.Context()))
	return path
}

func insertFaultDocument(ctx context.Context, tx Executor, id string) ([]byte, error) {
	_, err := tx.ExecContext(ctx, `INSERT INTO documents VALUES(?,'converter',?,1)`, id, framevalue.Hash([]byte("original-release")))
	return []byte("document:" + id), err
}

func assertFaultDocumentCount(t *testing.T, store Store, want int) {
	t.Helper()
	var count int
	if err := store.Read(t.Context(), func(tx Reader) error {
		return tx.QueryRowContext(t.Context(), `SELECT count(*) FROM documents`).Scan(&count)
	}); err != nil || count != want {
		t.Fatalf("business rows=%d, want %d; error=%v", count, want, err)
	}
}

func TestCanceledBeginDisposesOriginalConnection(t *testing.T) {
	for _, phase := range []string{"before begin", "after begin"} {
		for _, operation := range []string{"read", "update"} {
			t.Run(phase+"/"+operation, func(t *testing.T) {
				store, owner, _ := testStore(t)
				ctx, cancel := context.WithCancelCause(t.Context())
				defer cancel(nil)
				cause := errors.New("original transaction canceled")
				var interrupted atomic.Bool
				var disposed atomic.Int64
				interrupt := func(query string) error {
					if (query == "BEGIN" || query == "BEGIN IMMEDIATE") && interrupted.CompareAndSwap(false, true) {
						cancel(cause)
						return ctx.Err()
					}
					return nil
				}
				fault := transactionFault{afterClose: func() { disposed.Add(1) }}
				if phase == "before begin" {
					fault.beforeExec = interrupt
				} else {
					fault.afterExec = interrupt
				}
				installTransactionFault(t, store, fault)
				var err error
				if operation == "read" {
					err = store.Read(ctx, func(Reader) error { t.Error("read ran without an acknowledged begin"); return nil })
				} else {
					err = owner.Update(ctx, func(context.Context, Executor) error { t.Error("update ran without an acknowledged begin"); return nil })
				}
				if _, ok := errors.AsType[*modernc.Error](err); ok {
					t.Fatalf("canceled begin introduced a SQLite failure: %v", err)
				}
				if !errors.Is(err, context.Canceled) || !errors.Is(err, cause) {
					t.Fatalf("original cancellation was lost: %v", err)
				}
				if disposed.Load() != 1 {
					t.Fatalf("original connection disposals = %d, want one", disposed.Load())
				}
				assertFaultDocumentCount(t, store, 0)
			})
		}
	}
}

func TestCommitResponseLossSettlesOriginalDurableConclusion(t *testing.T) {
	store, owner, admission := testStore(t)
	request := []byte("commit-response-loss")
	id, err := owner.Prepare(t.Context(), request)
	testcheck.NoError(t, err)
	var lost atomic.Bool
	var disposed atomic.Int64
	installTransactionFault(t, store, transactionFault{
		afterExec: func(query string) error {
			if query == "COMMIT" && lost.CompareAndSwap(false, true) {
				return errors.New("original commit acknowledgement lost")
			}
			return nil
		},
		afterClose: func() { disposed.Add(1) },
	})
	mutations := 0
	settlement, err := owner.Commit(t.Context(), id, request, func(ctx context.Context, tx Executor) ([]byte, error) {
		mutations++
		return insertFaultDocument(ctx, tx, "committed")
	})
	if err != nil || settlement.State != framehost.Committed || !lost.Load() || disposed.Load() != 1 {
		t.Fatalf("original commit reconciliation: %+v error=%v lost=%t disposed=%d", settlement, err, lost.Load(), disposed.Load())
	}
	testcheck.ErrorIs(t, admission.Admit(t.Context(), func(ctx context.Context) error { return admission.CheckUnused(ctx, "converter") }), framehost.ErrInUse, "reopened admission missed the original committed dependency")
	_, err = owner.Commit(t.Context(), id, request, func(context.Context, Executor) ([]byte, error) {
		mutations++
		return nil, nil
	})
	if err != nil || mutations != 1 {
		t.Fatalf("original commit replayed: mutations=%d error=%v", mutations, err)
	}
	assertFaultDocumentCount(t, store, 1)
}

func TestInFlightCommitRetainsAdmissionThroughCallerCancellation(t *testing.T) {
	for _, phase := range []string{"before-commit", "after-commit"} {
		t.Run(phase, func(t *testing.T) {
			store, owner, admission := testStore(t)
			request := []byte(phase)
			id, err := owner.Prepare(t.Context(), request)
			testcheck.NoError(t, err)
			reached, release := make(chan struct{}), make(chan struct{})
			var releaseOnce sync.Once
			unblock := func() { releaseOnce.Do(func() { close(release) }) }
			defer unblock()
			var injected atomic.Bool
			block := func(query string) error {
				if query == "COMMIT" && injected.CompareAndSwap(false, true) {
					close(reached)
					<-release
				}
				return nil
			}
			fault := transactionFault{beforeExec: block}
			if phase == "after-commit" {
				fault = transactionFault{afterExec: block}
			}
			path := installTransactionFault(t, store, fault)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			type result struct {
				settlement Settlement
				err        error
			}
			completed := make(chan result, 1)
			go func() {
				settlement, err := owner.Commit(ctx, id, request, func(ctx context.Context, tx Executor) ([]byte, error) {
					return insertFaultDocument(ctx, tx, phase)
				})
				completed <- result{settlement, err}
			}()
			testcheck.Await(t, t.Context(), reached, "original COMMIT was not reached")
			cancel()
			reader, err := sql.Open("sqlite", path)
			testcheck.NoError(t, err)
			var visible int
			err = reader.QueryRowContext(t.Context(), `SELECT count(*) FROM documents`).Scan(&visible)
			if closeErr := reader.Close(); err != nil || closeErr != nil {
				t.Fatal(errors.Join(err, closeErr))
			}
			want := 0
			if phase == "after-commit" {
				want = 1
			}
			if visible != want {
				t.Fatalf("fault did not bracket the real SQLite COMMIT: visible=%d want=%d", visible, want)
			}
			wait, stop := context.WithTimeout(t.Context(), 25*time.Millisecond)
			var entered bool
			err = admission.Admit(wait, func(context.Context) error { entered = true; return nil })
			stop()
			if entered || !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("admission reopened around in-flight COMMIT: entered=%t error=%v", entered, err)
			}
			select {
			case value := <-completed:
				t.Fatalf("caller cancellation abandoned original COMMIT: %+v", value)
			default:
			}
			unblock()
			value := <-completed
			if value.err != nil || value.settlement.State != framehost.Committed {
				t.Fatalf("known commit lost to cancellation: %+v error=%v", value.settlement, value.err)
			}
			testcheck.ErrorIs(t, admission.Admit(t.Context(), func(ctx context.Context) error { return admission.CheckUnused(ctx, "converter") }), framehost.ErrInUse, "post-commit change missed the new dependency")
		})
	}
}

func TestFailedRollbackJoinsOriginalConnectionDisposal(t *testing.T) {
	store, owner, admission := testStore(t)
	request := []byte("rollback-disposal")
	id, err := owner.Prepare(t.Context(), request)
	testcheck.NoError(t, err)
	reached, release := make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	defer unblock()
	var failed atomic.Bool
	var disposed atomic.Int64
	installTransactionFault(t, store, transactionFault{
		beforeExec: func(query string) error {
			if query == "ROLLBACK" && failed.CompareAndSwap(false, true) {
				close(reached)
				<-release
				return errors.New("rollback completion unavailable")
			}
			return nil
		},
		afterClose: func() { disposed.Add(1) },
	})
	mutationFailure := errors.New("business mutation rejected")
	type result struct {
		settlement Settlement
		err        error
	}
	completed := make(chan result, 1)
	go func() {
		settlement, err := owner.Commit(t.Context(), id, request, func(ctx context.Context, tx Executor) ([]byte, error) {
			_, err := insertFaultDocument(ctx, tx, "must-rollback")
			return nil, errors.Join(err, mutationFailure)
		})
		completed <- result{settlement, err}
	}()
	<-reached
	wait, stop := context.WithTimeout(t.Context(), 25*time.Millisecond)
	err = admission.Admit(wait, func(context.Context) error { t.Error("admission reopened before rollback/disposal"); return nil })
	stop()
	testcheck.ErrorIs(t, err, context.DeadlineExceeded, "rollback wait did not retain admission")
	unblock()
	value := <-completed
	if value.settlement.State != framehost.NotCommitted || !errors.Is(value.err, mutationFailure) || disposed.Load() != 1 {
		t.Fatalf("original disposal did not settle rollback: %+v error=%v disposed=%d", value.settlement, value.err, disposed.Load())
	}
	testcheck.ErrorIs(t, admission.Admit(t.Context(), func(context.Context) error { return nil }), nil, "confirmed disposal left an unresolved admission")
	assertFaultDocumentCount(t, store, 0)
	_, err = owner.Commit(t.Context(), id, request, func(context.Context, Executor) ([]byte, error) {
		t.Fatal("the original rejected mutation replayed")
		return nil, nil
	})
	testcheck.NoError(t, err)
}

func TestPrepareResponseLossPreservesOneIssuedIntent(t *testing.T) {
	store, owner, _ := testStore(t)
	var lost atomic.Bool
	installTransactionFault(t, store, transactionFault{afterExec: func(query string) error {
		if query == "COMMIT" && lost.CompareAndSwap(false, true) {
			return errors.New("intent allocation acknowledgement lost")
		}
		return nil
	}})
	request := []byte("prepared-not-dispatched")
	id, err := owner.Prepare(t.Context(), request)
	if err != nil || !lost.Load() || id.Sequence != 1 {
		t.Fatalf("original allocated intent: %+v error=%v injected=%t", id, err, lost.Load())
	}
	pending, err := owner.Settlement(t.Context(), id, request)
	if err != nil || pending.ID != id || pending.State != framehost.CommitIndeterminate {
		t.Fatalf("issued intent lost or duplicated: %+v error=%v", pending, err)
	}
	assertFaultDocumentCount(t, store, 0)
	next, err := owner.Prepare(t.Context(), []byte("next"))
	if err != nil || next.Sequence != id.Sequence+1 {
		t.Fatalf("allocation acknowledgement created a sequence hole: %+v error=%v", next, err)
	}
}

func TestStoreCloseJoinsAnInFlightOriginalCommit(t *testing.T) {
	store, owner, _ := testStore(t)
	request := []byte("close-with-commit")
	id, err := owner.Prepare(t.Context(), request)
	testcheck.NoError(t, err)
	reached, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	defer unblock()
	var blocked atomic.Bool
	path := installTransactionFault(t, store, transactionFault{beforeExec: func(query string) error {
		if query == "COMMIT" && blocked.CompareAndSwap(false, true) {
			close(reached)
			<-release
		}
		return nil
	}})
	type commitResult struct {
		settlement Settlement
		err        error
	}
	committed := make(chan commitResult, 1)
	go func() {
		settlement, err := owner.Commit(t.Context(), id, request, func(ctx context.Context, tx Executor) ([]byte, error) {
			return insertFaultDocument(ctx, tx, "closing")
		})
		committed <- commitResult{settlement, err}
	}()
	<-reached
	closed := make(chan error, 1)
	go func() { closed <- store.Close() }()
	wait, cancel := context.WithTimeout(t.Context(), 25*time.Millisecond)
	defer cancel()
	select {
	case err := <-closed:
		t.Fatalf("Store.Close completed while original COMMIT could still run: %v", err)
	case <-wait.Done():
	}
	if lock, err := acquireAuthority(path); err == nil {
		_ = lock.Close()
		t.Fatal("in-flight original COMMIT lost its file authority")
	}
	unblock()
	value := <-committed
	if value.settlement.State != framehost.Committed || value.err != nil && !errors.Is(value.err, frame.ErrClosed) {
		t.Fatalf("original commit result during shutdown: %+v error=%v", value.settlement, value.err)
	}
	testcheck.NoError(t, <-closed)
	reopened, err := Open(t.Context(), testConfig(path, framehost.NewAdmission()))
	testcheck.NoError(t, err)
	defer reopened.Close()
	original, _ := reopened.Owner("documents")
	settlement, err := original.Settlement(t.Context(), id, request)
	if err != nil || settlement.State != framehost.Committed {
		t.Fatalf("shutdown changed the original durable conclusion: %+v error=%v", settlement, err)
	}
	assertFaultDocumentCount(t, reopened, 1)
}

func TestBusinessRowUpdateFencesAnUnacknowledgedCommit(t *testing.T) {
	store, owner, a := testStore(t)
	lost := errors.New("commit reply lost")
	var injected atomic.Bool
	installTransactionFault(t, store, transactionFault{afterExec: func(query string) error {
		if query == "COMMIT" && injected.CompareAndSwap(false, true) {
			return lost
		}
		return nil
	}})
	err := owner.Update(t.Context(), func(ctx context.Context, tx Executor) error {
		_, err := insertFaultDocument(ctx, tx, "original")
		return err
	})
	if !errors.Is(err, lost) || !errors.Is(err, ErrIndeterminate) || !errors.Is(a.RecoveryError(), framehost.ErrRecoveryRequired) {
		t.Fatalf("unacknowledged business commit reopened admission: %v %v", err, a.RecoveryError())
	}
	assertFaultDocumentCount(t, store, 1)
}

func TestStandaloneCloseJoinsAdmittedTransaction(t *testing.T) {
	database, err := OpenSchema(t.Context(), ":memory:", []string{`CREATE TABLE facts (value TEXT)`})
	testcheck.NoError(t, err)
	defer database.Close()
	entered, release := make(chan struct{}), make(chan struct{})
	finished := make(chan error, 1)
	go func() {
		finished <- database.RunInTx(t.Context(), func(ctx context.Context) error {
			close(entered)
			<-release
			_, err := database.Executor(ctx).ExecContext(ctx, `INSERT INTO facts VALUES ('original')`)
			return err
		})
	}()
	<-entered
	closing := make(chan error, 1)
	go func() { closing <- database.Close() }()
	for !database.isClosing() {
		runtime.Gosched()
	}
	testcheck.ErrorIs(t, database.RunReadSnapshot(t.Context(), func(context.Context) error { t.Error("new read entered closing database"); return nil }), frame.ErrClosed, "closing admission")
	select {
	case err := <-closing:
		close(release)
		<-finished
		t.Fatalf("close bypassed original transaction: %v", err)
	default:
	}
	close(release)
	testcheck.NoError(t, <-finished)
	testcheck.NoError(t, <-closing)
}

func TestStandaloneConnectionRequiresOriginalTransaction(t *testing.T) {
	database, err := OpenSchema(t.Context(), ":memory:", []string{`CREATE TABLE facts (value TEXT)`})
	testcheck.NoError(t, err)
	defer database.Close()
	_, err = database.Executor(t.Context()).ExecContext(t.Context(), `INSERT INTO facts VALUES ('outside')`)
	testcheck.ErrorIs(t, err, sql.ErrTxDone, "unscoped executor admitted work")
}

func TestDatabaseCopiesJoinTheOriginalTransaction(t *testing.T) {
	database, err := OpenSchema(t.Context(), ":memory:", []string{`CREATE TABLE facts (value TEXT)`})
	testcheck.NoError(t, err)
	defer database.Close()
	duplicate := database
	testcheck.NoError(t, database.RunInTx(t.Context(), func(ctx context.Context) error {
		return duplicate.RunInTx(ctx, func(ctx context.Context) error {
			_, err := duplicate.Executor(ctx).ExecContext(ctx, `INSERT INTO facts VALUES ('original')`)
			return err
		})
	}))
	testcheck.NoError(t, duplicate.Close())
	if err := database.Read(t.Context(), func(Reader) error { t.Fatal("copy close did not close original owner"); return nil }); !errors.Is(err, frame.ErrClosed) {
		t.Fatal(err)
	}
}

func TestUnresolvedCommitClosesItsOriginalDatabaseAfterHandleReplacement(t *testing.T) {
	cause := errors.New("original commit acknowledgement lost")
	database := cursorFaultDatabase(t, transactionFault{afterExec: func(query string) error {
		if query == "COMMIT" {
			return cause
		}
		return nil
	}})
	original := database
	defer original.Close()
	replacement, err := OpenSchema(t.Context(), ":memory:", []string{`CREATE TABLE facts (value TEXT)`})
	testcheck.NoError(t, err)
	defer replacement.Close()
	err = database.RunIndependentTx(t.Context(), func(ctx context.Context) error {
		if _, err := database.Executor(ctx).ExecContext(ctx, `INSERT INTO facts VALUES ('original')`); err != nil {
			return err
		}
		database = replacement
		return nil
	})
	if !errors.Is(err, cause) || !errors.Is(err, ErrIndeterminate) {
		t.Fatalf("original commit lost its evidence: %v", err)
	}
	testcheck.ErrorIs(t, replacement.RunInTx(t.Context(), func(ctx context.Context) error {
		_, err := replacement.Executor(ctx).ExecContext(ctx, `INSERT INTO facts VALUES ('replacement')`)
		return err
	}), nil, "original commit sealed an unrelated database")
	if !errors.Is(original.transactionFailure(), cause) {
		t.Fatal("original database escaped its recovery boundary")
	}
}

func TestStandaloneUnresolvedCommitFencesQueuedTransactions(t *testing.T) {
	committing, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	cause := errors.New("commit acknowledgement lost")
	var commitIntercepted, closeObserved, fencedBeforeClose atomic.Bool
	var database Database
	database = cursorFaultDatabase(t, transactionFault{
		afterExec: func(query string) error {
			if query == "COMMIT" && commitIntercepted.CompareAndSwap(false, true) {
				close(committing)
				<-release
				return cause
			}
			return nil
		},
		beforeClose: func() error {
			if closeObserved.CompareAndSwap(false, true) {
				fencedBeforeClose.Store(errors.Is(database.transactionFailure(), frame.ErrClosed))
			}
			return nil
		},
	})
	original := make(chan error, 1)
	go func() { original <- database.RunInTx(t.Context(), func(context.Context) error { return nil }) }()
	<-committing
	queued := make(chan error, 1)
	go func() {
		queued <- database.RunInTx(t.Context(), func(context.Context) error {
			t.Error("queued callback entered after an unresolved commit")
			return nil
		})
	}()
	deadline := time.After(5 * time.Second)
	for database.db.Stats().WaitCount == 0 {
		select {
		case <-deadline:
			t.Fatal("second transaction did not queue behind the original")
		default:
			runtime.Gosched()
		}
	}
	unblock()
	if err := <-original; !errors.Is(err, cause) || !errors.Is(err, ErrIndeterminate) {
		t.Fatalf("unresolved original outcome: %v", err)
	}
	testcheck.ErrorIs(t, <-queued, frame.ErrClosed, "queued transaction was not fenced")
	if !fencedBeforeClose.Load() {
		t.Fatal("original connection was released before admission was fenced")
	}
}

func TestStandaloneRollbackPreservesCallbackAndCancellationCauses(t *testing.T) {
	database, err := OpenSchema(t.Context(), ":memory:", []string{`CREATE TABLE facts (value TEXT)`})
	testcheck.NoError(t, err)
	defer database.Close()
	callbackCause := errors.New("callback rejected")
	cancellationCause := errors.New("caller canceled")
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	err = database.RunInTx(ctx, func(ctx context.Context) error {
		if _, err := database.Executor(ctx).ExecContext(ctx, `INSERT INTO facts VALUES ('original')`); err != nil {
			return err
		}
		cancel(cancellationCause)
		return callbackCause
	})
	if !errors.Is(err, callbackCause) || !errors.Is(err, cancellationCause) || !errors.Is(err, context.Canceled) {
		t.Fatalf("original failure causes were lost: %v", err)
	}
	var count int
	if err := database.Read(t.Context(), func(reader Reader) error {
		return reader.QueryRowContext(t.Context(), `SELECT count(*) FROM facts`).Scan(&count)
	}); err != nil || count != 0 {
		t.Fatalf("original transaction was not rolled back: count=%d error=%v", count, err)
	}
}

func (d *databaseOwner) isClosing() bool {
	d.lifecycleMu.Lock()
	defer d.lifecycleMu.Unlock()
	return d.closing
}

func requireUnauthorized(t *testing.T, reader Reader, statement string) {
	t.Helper()
	rows, err := reader.QueryContext(t.Context(), statement)
	if rows != nil {
		for rows.Next() {
		}
		err = errors.Join(err, rows.Err(), rows.Close())
	}
	var denied *modernc.Error
	if !errors.As(err, &denied) || denied.Code()&primaryResultMask != sqlite3.SQLITE_AUTH {
		t.Fatalf("statement escaped its authority: %s; error=%v", statement, err)
	}
}

func TestReaderCannotPromoteItsOriginalConnection(t *testing.T) {
	store, _, _ := testStore(t)
	err := store.Read(t.Context(), func(reader Reader) error {
		for _, statement := range []string{
			`PRAGMA query_only=OFF`,
			`PRAGMA query_only=''`,
			`PRAGMA foreign_keys=OFF`,
			`PRAGMA writable_schema=ON`,
			`PRAGMA journal_mode=DELETE`,
			`PRAGMA query_only=OFF; INSERT INTO documents VALUES('escaped','p','r',1) RETURNING id`,
			`INSERT INTO documents VALUES('escaped','p','r',1) RETURNING id`,
			`DELETE FROM documents RETURNING id`,
			`CREATE TABLE escaped (id TEXT)`,
			`COMMIT`,
			`ROLLBACK`,
			`SAVEPOINT escaped`,
			`ATTACH DATABASE ':memory:' AS escaped`,
		} {
			t.Run(statement, func(t *testing.T) { requireUnauthorized(t, reader, statement) })
		}
		return nil
	})
	testcheck.NoError(t, err)
	assertFaultDocumentCount(t, store, 0)
}

func TestMutationCannotReplaceConnectionOwnerControl(t *testing.T) {
	store, owner, _ := testStore(t)
	reject := errors.New("reject original mutation")
	err := owner.Update(t.Context(), func(ctx context.Context, executor Executor) error {
		if _, err := executor.ExecContext(ctx, `INSERT INTO documents VALUES('original','p','r',1)`); err != nil {
			return err
		}
		for _, statement := range []string{
			`COMMIT`, `ROLLBACK`, `SAVEPOINT escaped`, `PRAGMA foreign_keys=OFF`,
			`PRAGMA query_only=''`, `PRAGMA busy_timeout=0`, `ATTACH DATABASE ':memory:' AS escaped`,
		} {
			t.Run(statement, func(t *testing.T) { requireUnauthorized(t, executor, statement) })
		}
		return reject
	})
	if !errors.Is(err, reject) {
		t.Fatal(err)
	}
	assertFaultDocumentCount(t, store, 0)
}

func TestNestedReaderCannotOutliveItsGrantInsideTheOriginalWriter(t *testing.T) {
	database, err := OpenSchema(t.Context(), filepath.Join(t.TempDir(), "read-grant.db"), []string{`CREATE TABLE facts (value TEXT)`})
	testcheck.NoError(t, err)
	defer database.Close()
	err = database.RunInTx(t.Context(), func(writer context.Context) error {
		var escaped Executor
		if err := database.RunReadSnapshot(writer, func(reader context.Context) error {
			access := database.Executor(reader)
			escaped = access
			requireUnauthorized(t, access, `PRAGMA query_only=''`)
			requireUnauthorized(t, access, `INSERT INTO facts VALUES('denied') RETURNING value`)
			return nil
		}); err != nil {
			return err
		}
		_, err := escaped.ExecContext(writer, `INSERT INTO facts VALUES('expired')`)
		testcheck.ErrorIs(t, err, sql.ErrTxDone, "read capability survived its own callback")
		_, err = database.Executor(writer).ExecContext(writer, `INSERT INTO facts VALUES('original writer')`)
		return err
	})
	testcheck.NoError(t, err)
	var count int
	if err := databaseQuery(database, t.Context(), `SELECT count(*) FROM facts`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("reader changed writer facts: count=%d error=%v", count, err)
	}
}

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
	t.Cleanup(func() { testcheck.Check(t, database.Close()) })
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
	testcheck.Await(t, ctx, access.done, "read callback did not seal its query authority")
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
	testcheck.Await(t, ctx, closeEntered, "owner did not join its original cursor close")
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

type transactionCut struct {
	Phase    string                `json:"phase"`
	IDs      []SubmissionID        `json:"ids,omitempty"`
	State    framehost.CommitState `json:"state,omitempty"`
	Recovery bool                  `json:"recovery,omitempty"`
}

func startTransactionCut(t *testing.T, phase string) (string, transactionCut, func()) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "cut.db")
	command := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestSQLiteTransactionCutChild$")
	command.Env = append(os.Environ(), "FRAME_TRANSACTION_CUT="+phase, "FRAME_TRANSACTION_PATH="+path)
	stdout, err := command.StdoutPipe()
	testcheck.NoError(t, err)
	stdin, err := command.StdinPipe()
	testcheck.NoError(t, err)
	var stderr bytes.Buffer
	command.Stderr = &stderr
	testcheck.NoError(t, command.Start())
	var stopped sync.Once
	kill := func() {
		stopped.Do(func() {
			if err := command.Process.Kill(); err != nil {
				t.Errorf("kill original SQLite owner: %v", err)
			}
			if err := command.Wait(); err == nil {
				t.Error("SQLite owner did not terminate at its injected cut")
			}
			_ = stdin.Close()
		})
	}
	t.Cleanup(kill)
	var cut transactionCut
	if err := json.NewDecoder(bufio.NewReader(stdout)).Decode(&cut); err != nil {
		kill()
		t.Fatalf("SQLite cut was not reached: %v; stderr=%s", err, stderr.String())
	}
	if cut.Phase != phase {
		t.Fatalf("wrong SQLite cut: %+v", cut)
	}
	return path, cut, kill
}

func TestUnresolvedCommitRecoversItsOriginalIntentAfterRestart(t *testing.T) {
	path, cut, kill := startTransactionCut(t, "unresolved-commit")
	if cut.State != framehost.CommitIndeterminate || !cut.Recovery || len(cut.IDs) != 1 {
		t.Errorf("unresolved original transaction was reported as settled: %+v", cut)
	}
	kill()
	admission := framehost.NewAdmission()
	store, err := Open(t.Context(), testConfig(path, admission))
	testcheck.NoError(t, err)
	defer store.Close()
	owner, err := store.Owner("documents")
	testcheck.NoError(t, err)
	if admission.RecoveryError() == nil {
		t.Fatal("reopening an unfinished original intent did not require recovery")
	}
	testcheck.NoError(t, owner.RecoverPrepared(t.Context()))
	testcheck.Equal(t, len(cut.IDs), 1, "child did not report its original issued intent")
	settlement, err := owner.Settlement(t.Context(), cut.IDs[0], []byte("unresolved-commit"))
	if err != nil || settlement.State != framehost.NotCommitted {
		t.Fatalf("original connection committed after process exit: %+v error=%v", settlement, err)
	}
	assertFaultDocumentCount(t, store, 0)
	if admission.RecoveryError() == nil {
		t.Fatal("one settlement cleared the host recovery barrier")
	}
	testcheck.NoError(t, admission.Recover(t.Context(), func(context.Context) error { return nil }))
	_, err = owner.Commit(t.Context(), cut.IDs[0], []byte("unresolved-commit"), func(context.Context, Executor) ([]byte, error) {
		t.Fatal("the unresolved original transaction replayed after recovery")
		return nil, nil
	})
	testcheck.NoError(t, err)
}

func TestPrepareAcknowledgementCrashRecoversAllocatedOriginalIntent(t *testing.T) {
	path, _, kill := startTransactionCut(t, "prepare-committed")
	kill()
	admission := framehost.NewAdmission()
	store, err := Open(t.Context(), testConfig(path, admission))
	testcheck.NoError(t, err)
	defer store.Close()
	owner, _ := store.Owner("documents")
	var count int
	id := SubmissionID{Store: store.id, Owner: owner.id}
	testcheck.NoError(t, store.Read(t.Context(), func(tx Reader) error {
		return tx.QueryRowContext(t.Context(), `SELECT COUNT(*),MIN(sequence) FROM frame_submissions WHERE owner_id=?`, owner.id).Scan(&count, &id.Sequence)
	}))
	if count != 1 || id.Sequence != 1 {
		t.Fatalf("allocation response loss left %d intents at sequence %d", count, id.Sequence)
	}
	pending, err := owner.Settlement(t.Context(), id, []byte("prepare-committed"))
	testcheck.NoError(t, err)
	testcheck.Equal(t, pending.State, framehost.CommitIndeterminate, "allocation became a business outcome")
	if admission.RecoveryError() == nil {
		t.Fatal("undelivered Prepared intent did not fence normal admission")
	}
	assertFaultDocumentCount(t, store, 0)
	testcheck.NoError(t, owner.RecoverPrepared(t.Context()))
	settlement, err := owner.Settlement(t.Context(), id, []byte("prepare-committed"))
	if err != nil || settlement.State != framehost.NotCommitted {
		t.Fatalf("undispatched allocation was not settled from its original evidence: %+v error=%v", settlement, err)
	}
	testcheck.NoError(t, admission.Recover(t.Context(), func(context.Context) error { return nil }))
	_, err = owner.Commit(t.Context(), id, []byte("prepare-committed"), func(context.Context, Executor) ([]byte, error) {
		t.Fatal("an allocation with a settled original outcome dispatched on replay")
		return nil, nil
	})
	testcheck.NoError(t, err)
	next, err := owner.Prepare(t.Context(), []byte("after-recovery"))
	if err != nil || next.Sequence != id.Sequence+1 {
		t.Fatalf("allocated sequence was lost or reused: %+v error=%v", next, err)
	}
}

func TestCompactionCrashKeepsWatermarkAndEvidenceAtomic(t *testing.T) {
	for _, phase := range []string{"compact-deleted", "compact-watermark", "compact-committed"} {
		t.Run(phase, func(t *testing.T) {
			path, cut, kill := startTransactionCut(t, phase)
			kill()
			store, err := Open(t.Context(), testConfig(path, framehost.NewAdmission()))
			testcheck.NoError(t, err)
			defer store.Close()
			owner, _ := store.Owner("documents")
			if len(cut.IDs) != 2 {
				t.Fatalf("compaction did not retain its original issued range: %+v", cut)
			}
			var watermark uint64
			testcheck.NoError(t, store.Read(t.Context(), func(tx Reader) error {
				return tx.QueryRowContext(t.Context(), `SELECT compacted_through FROM frame_owners WHERE id='documents'`).Scan(&watermark)
			}))
			wantWatermark := uint64(0)
			if phase == "compact-committed" {
				wantWatermark = cut.IDs[1].Sequence
			}
			if watermark != wantWatermark {
				t.Fatalf("watermark=%d, want original committed value %d", watermark, wantWatermark)
			}
			for index, id := range cut.IDs {
				request := []byte([]string{"first", "second"}[index])
				settlement, err := owner.Settlement(t.Context(), id, request)
				if phase == "compact-committed" {
					if !errors.Is(err, ErrEvidenceExpired) {
						t.Fatalf("committed watermark retained/recreated expired evidence: %+v error=%v", settlement, err)
					}
				} else if err != nil || settlement.State != framehost.Committed {
					t.Fatalf("uncommitted compaction lost original evidence: %+v error=%v", settlement, err)
				}
				_, err = owner.Commit(t.Context(), id, request, func(context.Context, Executor) ([]byte, error) {
					t.Fatal("compacted or original terminal operation replayed")
					return nil, nil
				})
				if phase == "compact-committed" {
					testcheck.ErrorIs(t, err, ErrEvidenceExpired, "expired replay was not refused")
				} else if err != nil {
					t.Fatal(err)
				}
			}
			assertFaultDocumentCount(t, store, 2)
			next, err := owner.Prepare(t.Context(), []byte("third"))
			if err != nil || next.Sequence != cut.IDs[1].Sequence+1 {
				t.Fatalf("compaction reused an original operation identity: %+v error=%v", next, err)
			}
		})
	}
}

func TestSQLiteTransactionCutChild(t *testing.T) {
	phase := os.Getenv("FRAME_TRANSACTION_CUT")
	if phase == "" {
		return
	}
	admission := framehost.NewAdmission()
	store, err := Open(context.Background(), testConfig(os.Getenv("FRAME_TRANSACTION_PATH"), admission))
	testcheck.NoError(t, err)
	owner, _ := store.Owner("documents")
	cut := transactionCut{Phase: phase}
	pause := func() {
		testcheck.NoError(t, json.NewEncoder(os.Stdout).Encode(cut))
		_, _ = io.Copy(io.Discard, os.Stdin)
		t.Fatal("parent did not SIGKILL the original owner at the declared cut")
	}
	if phase == "prepare-committed" {
		var reached atomic.Bool
		installTransactionFault(t, store, transactionFault{afterExec: func(query string) error {
			if query == "COMMIT" && reached.CompareAndSwap(false, true) {
				pause()
			}
			return nil
		}})
		_, err = owner.Prepare(t.Context(), []byte(phase))
		t.Fatalf("Prepare returned before the selected crash cut: %v", err)
	}
	if phase == "unresolved-commit" {
		id, err := owner.Prepare(t.Context(), []byte(phase))
		testcheck.NoError(t, err)
		cut.IDs = []SubmissionID{id}
		installTransactionFault(t, store, transactionFault{
			beforeExec: func(query string) error {
				if query == "COMMIT" || query == "ROLLBACK" {
					return errors.New("original transaction completion is unavailable")
				}
				return nil
			},
		})
		settlement, err := owner.Commit(t.Context(), id, []byte(phase), func(ctx context.Context, tx Executor) ([]byte, error) {
			return insertFaultDocument(ctx, tx, "still-uncommitted")
		})
		if !errors.Is(err, ErrIndeterminate) {
			t.Fatalf("original transaction was not left unresolved: %+v error=%v", settlement, err)
		}
		cut.State = settlement.State
		cut.Recovery = errors.Is(admission.RecoveryError(), framehost.ErrRecoveryRequired)
		testcheck.NoError(t, store.Close())
		pause()
	}
	if !strings.HasPrefix(phase, "compact-") {
		t.Fatalf("unknown transaction cut %q", phase)
	}
	for _, request := range []string{"first", "second"} {
		id, err := owner.Prepare(t.Context(), []byte(request))
		testcheck.NoError(t, err)
		if _, err := owner.Commit(t.Context(), id, []byte(request), func(ctx context.Context, tx Executor) ([]byte, error) {
			return insertFaultDocument(ctx, tx, request)
		}); err != nil {
			t.Fatal(err)
		}
		cut.IDs = append(cut.IDs, id)
	}
	installTransactionFault(t, store, transactionFault{afterExec: func(query string) error {
		if phase == "compact-deleted" && strings.HasPrefix(query, "DELETE FROM frame_submissions ") ||
			phase == "compact-watermark" && strings.HasPrefix(query, "UPDATE frame_owners SET compacted_through=") ||
			phase == "compact-committed" && query == "COMMIT" {
			pause()
		}
		return nil
	}})
	testcheck.NoError(t, owner.Compact(t.Context(), cut.IDs[1].Sequence))
	t.Fatal("compaction returned before the selected crash cut")
}
