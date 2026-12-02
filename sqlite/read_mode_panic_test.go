package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"sync/atomic"
	"testing"

	modernc "modernc.org/sqlite"
)

func statementPolicyRestoreFault(after bool, failure error) transactionFault {
	reading := false
	reject := func(authorizer modernc.AuthorizerFn) error {
		if authorizer == nil {
			return nil
		}
		if authorizer(modernc.AuthInsert, "", "", "", "") == modernc.AuthorizerDeny {
			reading = true
			return nil
		}
		if reading {
			reading = false
			return failure
		}
		return nil
	}
	if after {
		return transactionFault{afterAuthorize: reject}
	}
	return transactionFault{beforeAuthorize: reject}
}

func capturePanic(read func()) (recovered any) {
	defer func() { recovered = recover() }()
	read()
	return nil
}

func TestStoreReadPanicPreservesUnconfirmedPolicyCleanup(t *testing.T) {
	for _, after := range []bool{false, true} {
		name := "restore-failed"
		if after {
			name = "restore-acknowledgement-lost"
		}
		t.Run(name, func(t *testing.T) {
			store, owner, _ := testStore(t)
			panicCause := errors.New("reader panicked")
			restoreCause := errors.New("statement policy restoration is unconfirmed")
			var closed atomic.Int32
			fault := statementPolicyRestoreFault(after, restoreCause)
			fault.afterClose = func() { closed.Add(1) }
			installTransactionFault(t, store, fault)
			recovered := capturePanic(func() {
				_ = store.Read(t.Context(), func(Reader) error { panic(panicCause) })
			})
			failure, ok := recovered.(error)
			if !ok || !errors.Is(failure, panicCause) || !errors.Is(failure, restoreCause) || !errors.Is(failure, errStatementPolicyUnconfirmed) {
				t.Fatalf("panic lost its connection cleanup evidence: %v", recovered)
			}
			if closed.Load() != 1 {
				t.Fatalf("unconfirmed read mode returned its original connection to the pool: closes=%d", closed.Load())
			}
			if _, err := owner.Prepare(t.Context(), []byte("next write")); err != nil {
				t.Fatalf("read panic poisoned the next write: %v", err)
			}
		})
	}
}

func TestNestedReadPanicCannotEraseOriginalDiscardObligation(t *testing.T) {
	for _, after := range []bool{false, true} {
		name := "restore-failed"
		if after {
			name = "restore-acknowledgement-lost"
		}
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "owned.db")
			seed, err := OpenSchema(t.Context(), path, []string{`CREATE TABLE facts (value TEXT NOT NULL)`})
			if err != nil {
				t.Fatal(err)
			}
			if err := seed.Close(); err != nil {
				t.Fatal(err)
			}
			panicCause := errors.New("nested reader panicked")
			restoreCause := errors.New("nested statement policy restoration is unconfirmed")
			var closed atomic.Int32
			fault := statementPolicyRestoreFault(after, restoreCause)
			fault.afterClose = func() { closed.Add(1) }
			database := Database{databaseOwner: &databaseOwner{db: sql.OpenDB(cursorConnector{Connector: &faultConnector{driver: &modernc.Driver{}, dsn: storeDataSource(path), fault: fault}})}}
			database.db.SetMaxOpenConns(1)
			database.db.SetMaxIdleConns(1)
			defer database.Close()
			var recovered any
			err = database.RunInTx(t.Context(), func(ctx context.Context) error {
				if _, err := database.Executor(ctx).ExecContext(ctx, `INSERT INTO facts VALUES('must rollback')`); err != nil {
					return err
				}
				recovered = capturePanic(func() {
					_ = database.RunReadSnapshot(ctx, func(context.Context) error { panic(panicCause) })
				})
				return nil
			})
			failure, ok := recovered.(error)
			if !ok || !errors.Is(failure, panicCause) || !errors.Is(failure, restoreCause) {
				t.Fatalf("nested panic lost its original evidence: %v", recovered)
			}
			if !errors.Is(err, errStatementPolicyUnconfirmed) || !errors.Is(err, restoreCause) || closed.Load() != 1 {
				t.Fatalf("caught panic erased the original owner's cleanup obligation: error=%v closes=%d", err, closed.Load())
			}
			observer, err := sql.Open("sqlite", path)
			if err != nil {
				t.Fatal(err)
			}
			defer observer.Close()
			var count int
			if err := observer.QueryRowContext(t.Context(), `SELECT count(*) FROM facts`).Scan(&count); err != nil || count != 0 {
				t.Fatalf("tainted transaction committed: count=%d error=%v", count, err)
			}
			if err := database.RunInTx(t.Context(), func(ctx context.Context) error {
				_, err := database.Executor(ctx).ExecContext(ctx, `INSERT INTO facts VALUES('next write')`)
				return err
			}); err != nil {
				t.Fatalf("nested read mode poisoned the next owner: %v", err)
			}
		})
	}
}

func TestOwnerGrantRestorationFailureRollsBackAndDiscards(t *testing.T) {
	for _, after := range []bool{false, true} {
		name := "restore-failed"
		if after {
			name = "restore-acknowledgement-lost"
		}
		t.Run(name, func(t *testing.T) {
			store, owner, _ := testStore(t)
			restoreCause := errors.New("schema grant restoration is unconfirmed")
			var closed atomic.Int32
			fault := statementPolicyRestoreFault(after, restoreCause)
			fault.afterClose = func() { closed.Add(1) }
			installTransactionFault(t, store, fault)
			err := owner.Update(t.Context(), func(ctx context.Context, tx Executor) error {
				_, err := insertFaultDocument(ctx, tx, "must-rollback")
				return err
			})
			if !errors.Is(err, restoreCause) || !errors.Is(err, errStatementPolicyUnconfirmed) || closed.Load() != 1 {
				t.Fatalf("schema grant lost its cleanup obligation: error=%v closes=%d", err, closed.Load())
			}
			var count int
			if err := store.db.QueryRowContext(t.Context(), `SELECT count(*) FROM documents`).Scan(&count); err != nil || count != 0 {
				t.Fatalf("uncertain policy committed its mutation: count=%d error=%v", count, err)
			}
			if _, err := owner.Prepare(t.Context(), []byte("next original request")); err != nil {
				t.Fatalf("discarded connection retained authority: %v", err)
			}
		})
	}
}

func TestCallbackConclusionKeepsEveryFailure(t *testing.T) {
	callback, cleanup := errors.New("callback"), errors.New("cleanup")
	if err := concludeCallback(nil, callback, cleanup); !errors.Is(err, callback) || !errors.Is(err, cleanup) {
		t.Fatalf("returned failures were not joined: %v", err)
	}
	conclude := func(recovered any, cleanup error) (panicked any) {
		defer func() { panicked = recover() }()
		_ = concludeCallback(recovered, nil, cleanup)
		return nil
	}
	original := struct{ value string }{"original"}
	if panicked := conclude(original, nil); panicked != original {
		t.Fatalf("callback panic was replaced: %v", panicked)
	}
	panicked, _ := conclude(callback, cleanup).(error)
	if !errors.Is(panicked, callback) || !errors.Is(panicked, cleanup) {
		t.Fatalf("cleanup failure was hidden by the callback panic: %v", panicked)
	}
}
