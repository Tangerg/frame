package sqlite_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go/sqlite"
)

func TestWALAdmissionKeepsCallerCancellationBeforeSchemaInitialization(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollback.db")
	blocker, err := sql.Open("sqlite", path)
	testcheck.NoError(t, err)
	defer blocker.Close()
	for _, statement := range seededSchema {
		if _, err := blocker.ExecContext(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
	read, err := blocker.BeginTx(t.Context(), &sql.TxOptions{ReadOnly: true})
	testcheck.NoError(t, err)
	defer read.Rollback()
	var value string
	testcheck.NoError(t, read.QueryRowContext(t.Context(), `SELECT value FROM identity WHERE id=1`).Scan(&value))
	cause := errors.New("wal admission caller stopped")
	ctx, cancel := context.WithTimeoutCause(t.Context(), 25*time.Millisecond, cause)
	defer cancel()
	type result struct {
		db  sqlite.Database
		err error
	}
	settled := make(chan result, 1)
	go func() {
		db, err := sqlite.OpenSchema(ctx, path, seededSchema)
		settled <- result{db, err}
	}()
	var opened result
	// The error category alone cannot prove cancellation while the peer keeps
	// its lock: implicit driver setup can return the same error after waiting.
	select {
	case opened = <-settled:
	case <-time.After(time.Second):
		_ = read.Rollback()
		opened = <-settled
		if opened.db.Valid() {
			_ = opened.db.Close()
		}
		t.Fatalf("WAL admission ignored cancellation until the read owner released: %v", opened.err)
	}
	db, err := opened.db, opened.err
	if db.Valid() {
		_ = db.Close()
		t.Fatal("WAL conversion crossed another owner's read transaction")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("WAL admission did not wait with caller cancellation: %v", err)
	}
	if !errors.Is(err, cause) {
		t.Fatalf("WAL admission lost its caller's cancellation cause: %v", err)
	}
	testcheck.NoError(t, read.Rollback())
	db, err = sqlite.OpenSchema(t.Context(), path, seededSchema)
	testcheck.NoError(t, err)
	defer db.Close()
	observer, err := sql.Open("sqlite", path)
	testcheck.NoError(t, err)
	defer observer.Close()
	var mode string
	if err := observer.QueryRowContext(t.Context(), `PRAGMA journal_mode`).Scan(&mode); err != nil || mode != "wal" {
		t.Fatalf("admitted journal mode = %q, %v", mode, err)
	}
	if err := databaseQuery(db, t.Context(), `SELECT value FROM identity WHERE id=1`).Scan(&value); err != nil || value != "original" {
		t.Fatalf("original owner fact = %q, %v", value, err)
	}
}

func TestSchemaAdmissionSupportsExplicitMemoryDatabase(t *testing.T) {
	db, err := sqlite.OpenSchema(t.Context(), ":memory:", seededSchema)
	testcheck.NoError(t, err)
	defer db.Close()
	var value string
	if err := databaseQuery(db, t.Context(), `SELECT value FROM identity WHERE id=1`).Scan(&value); err != nil || value != "original" {
		t.Fatalf("memory owner fact = %q, %v", value, err)
	}
}

var seededSchema = []string{
	`CREATE TABLE IF NOT EXISTS identity (id INTEGER PRIMARY KEY, value TEXT NOT NULL)`,
	`INSERT OR IGNORE INTO identity VALUES (1, 'original')`,
}

func TestCurrentSchemaAdmissionDoesNotAcquireAnotherOwnersWriteSet(t *testing.T) {
	path := filepath.Join(t.TempDir(), "current.db")
	owner, err := sqlite.OpenSchema(t.Context(), path, seededSchema)
	testcheck.NoError(t, err)
	defer owner.Close()
	blocker, err := sql.Open("sqlite", "file:"+path+"?_txlock=immediate")
	testcheck.NoError(t, err)
	defer blocker.Close()
	write, err := blocker.BeginTx(t.Context(), nil)
	testcheck.NoError(t, err)
	defer write.Rollback()
	if _, err := write.ExecContext(t.Context(), `UPDATE identity SET value='uncommitted' WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	reader, err := sqlite.OpenSchema(t.Context(), path, seededSchema)
	if err != nil {
		t.Fatalf("current schema admission required a competing write-set: %v", err)
	}
	defer reader.Close()
	var value string
	testcheck.NoError(t, databaseQuery(reader, t.Context(), `SELECT value FROM identity WHERE id=1`).Scan(&value))
	if value != "original" {
		t.Fatalf("schema admission read an uncommitted owner fact: %q", value)
	}
}

func TestCurrentSchemaAdmissionNeverRecreatesAnOwnersMissingFact(t *testing.T) {
	path := filepath.Join(t.TempDir(), "current.db")
	owner, err := sqlite.OpenSchema(t.Context(), path, seededSchema)
	testcheck.NoError(t, err)
	if _, err := execDatabase(owner, t.Context(), `DELETE FROM identity`); err != nil {
		t.Fatal(err)
	}
	testcheck.NoError(t, owner.Close())
	reader, err := sqlite.OpenSchema(t.Context(), path, seededSchema)
	testcheck.NoError(t, err)
	defer reader.Close()
	var count int
	testcheck.NoError(t, databaseQuery(reader, t.Context(), `SELECT count(*) FROM identity`).Scan(&count))
	if count != 0 {
		t.Fatal("schema admission recreated an owner fact from initialization SQL")
	}
}

func TestConcurrentSchemaInitializationAdmitsOneOwnerFact(t *testing.T) {
	path := filepath.Join(t.TempDir(), "current.db")
	start := make(chan struct{})
	results := make(chan error, 2)
	for range 2 {
		go func() {
			<-start
			db, err := sqlite.OpenSchema(t.Context(), path, seededSchema)
			if err != nil {
				results <- err
				return
			}
			var count int
			err = databaseQuery(db, t.Context(), `SELECT count(*) FROM identity`).Scan(&count)
			if err == nil && count != 1 {
				err = fmt.Errorf("initialization facts = %d, want one", count)
			}
			results <- errors.Join(err, db.Close())
		}()
	}
	close(start)
	for range 2 {
		if err := <-results; err != nil {
			t.Error(err)
		}
	}
}

func TestSchemaRoundTripUsesSQLiteObjectDefinitions(t *testing.T) {
	statements := []string{`create table "user facts"(id INTEGER);`, `CREATE INDEX "by id" ON "user facts"(id)`, `INSERT INTO "user facts" VALUES (1)`}
	path := filepath.Join(t.TempDir(), "facts.db")
	for range 2 {
		db, err := sqlite.OpenSchema(t.Context(), path, statements)
		testcheck.NoError(t, err)
		var n int
		err = databaseQuery(db, t.Context(), `SELECT count(*) FROM "user facts"`).Scan(&n)
		if closeErr := db.Close(); err != nil || closeErr != nil || n != 1 {
			t.Fatalf("schema or seed changed after reopen: %d %v %v", n, err, closeErr)
		}
	}
}

func TestIndependentWriterCanCancelWhileAnotherOwnerHoldsTheSlot(t *testing.T) {
	path := filepath.Join(t.TempDir(), "busy.db")
	schema := []string{`CREATE TABLE facts (n INTEGER)`}
	owner, err := sqlite.OpenSchema(t.Context(), path, schema)
	testcheck.NoError(t, err)
	defer owner.Close()
	peer, err := sqlite.OpenSchema(t.Context(), path, schema)
	testcheck.NoError(t, err)
	defer peer.Close()
	blocker, err := sql.Open("sqlite", "file:"+path+"?_txlock=immediate")
	testcheck.NoError(t, err)
	defer blocker.Close()
	writer, err := blocker.BeginTx(t.Context(), nil)
	testcheck.NoError(t, err)
	defer writer.Rollback()
	cause := errors.New("caller stopped waiting")
	ctx, cancel := context.WithTimeoutCause(t.Context(), 50*time.Millisecond, cause)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- peer.RunIndependentTx(ctx, func(context.Context) error { t.Error("canceled writer ran"); return nil })
	}()
	select {
	case err := <-done:
		if !errors.Is(err, context.DeadlineExceeded) || !errors.Is(err, cause) {
			t.Fatalf("writer cancellation: %v", err)
		}
	case <-time.After(2 * time.Second):
		_ = writer.Rollback()
		<-done
		t.Fatal("BEGIN waited for the other writer despite cancellation")
	}
	testcheck.NoError(t, writer.Rollback())
	testcheck.NoError(t, peer.RunInTx(t.Context(), func(ctx context.Context) error {
		_, err := peer.Executor(ctx).ExecContext(ctx, "INSERT INTO facts VALUES(1)")
		return err
	}))
}
