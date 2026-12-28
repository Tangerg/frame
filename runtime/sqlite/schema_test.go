package sqlite_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Tangerg/frame/internal/testcheck"
	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/runtime/sqlite"
	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
	modernc "modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

func TestWALAdmissionKeepsCallerCancellationBeforeSchemaInitialization(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollback.db")
	blocker, err := sql.Open("sqlite", path)
	testcheck.NoError(t, err)
	defer blocker.Close()
	for _, statement := range seededSchema {
		_, err := blocker.ExecContext(t.Context(), statement)
		testcheck.NoError(t, err)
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
	testcheck.ErrorIs(t, err, context.DeadlineExceeded, "WAL admission did not wait with caller cancellation")
	testcheck.ErrorIs(t, err, cause, "WAL admission lost its caller's cancellation cause")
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
	if err := databaseQuery(t.Context(), db, `SELECT value FROM identity WHERE id=1`).Scan(&value); err != nil || value != "original" {
		t.Fatalf("original owner fact = %q, %v", value, err)
	}
}

func TestWALAdmissionWaitsForAnotherWriter(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollback.db")
	blocker, err := sql.Open("sqlite", "file:"+path+"?_txlock=immediate")
	testcheck.NoError(t, err)
	defer blocker.Close()
	writer, err := blocker.BeginTx(t.Context(), nil)
	testcheck.NoError(t, err)
	defer writer.Rollback()
	opened := make(chan error, 1)
	go func() {
		db, err := sqlite.OpenSchema(t.Context(), path, seededSchema)
		if err == nil {
			err = db.Close()
		}
		opened <- err
	}()
	select {
	case err := <-opened:
		t.Fatalf("WAL admission did not wait for the other writer: %v", err)
	case <-time.After(25 * time.Millisecond):
	}
	testcheck.NoError(t, writer.Rollback())
	testcheck.NoError(t, <-opened)
}

func TestSchemaAdmissionSupportsExplicitMemoryDatabase(t *testing.T) {
	db, err := sqlite.OpenSchema(t.Context(), ":memory:", seededSchema)
	testcheck.NoError(t, err)
	defer db.Close()
	var value string
	if err := databaseQuery(t.Context(), db, `SELECT value FROM identity WHERE id=1`).Scan(&value); err != nil || value != "original" {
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
	_, err = write.ExecContext(t.Context(), `UPDATE identity SET value='uncommitted' WHERE id=1`)
	testcheck.NoError(t, err)
	reader, err := sqlite.OpenSchema(t.Context(), path, seededSchema)
	testcheck.ErrorIs(t, err, nil, "current schema admission required a competing write-set")
	defer reader.Close()
	var value string
	testcheck.NoError(t, databaseQuery(t.Context(), reader, `SELECT value FROM identity WHERE id=1`).Scan(&value))
	testcheck.Equal(t, value, "original", "schema admission read an uncommitted owner fact")
}

func TestCurrentSchemaAdmissionNeverRecreatesAnOwnersMissingFact(t *testing.T) {
	path := filepath.Join(t.TempDir(), "current.db")
	owner, err := sqlite.OpenSchema(t.Context(), path, seededSchema)
	testcheck.NoError(t, err)
	_, err = execDatabase(t.Context(), owner, `DELETE FROM identity`)
	testcheck.NoError(t, err)
	testcheck.NoError(t, owner.Close())
	reader, err := sqlite.OpenSchema(t.Context(), path, seededSchema)
	testcheck.NoError(t, err)
	defer reader.Close()
	var count int
	testcheck.NoError(t, databaseQuery(t.Context(), reader, `SELECT count(*) FROM identity`).Scan(&count))
	testcheck.Equal(t, count, 0, "schema admission recreated an owner fact from initialization SQL")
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
			err = databaseQuery(t.Context(), db, `SELECT count(*) FROM identity`).Scan(&count)
			if err == nil && count != 1 {
				err = fmt.Errorf("initialization facts = %d, want one", count)
			}
			results <- errors.Join(err, db.Close())
		}()
	}
	close(start)
	for range 2 {
		testcheck.Check(t, <-results)
	}
}

func TestSchemaRoundTripUsesSQLiteObjectDefinitions(t *testing.T) {
	statements := []string{`create table "user facts"(id INTEGER);`, `CREATE INDEX "by id" ON "user facts"(id)`, `INSERT INTO "user facts" VALUES (1)`}
	path := filepath.Join(t.TempDir(), "facts.db")
	for range 2 {
		db, err := sqlite.OpenSchema(t.Context(), path, statements)
		testcheck.NoError(t, err)
		var n int
		err = databaseQuery(t.Context(), db, `SELECT count(*) FROM "user facts"`).Scan(&n)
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

func noSchemaReferences(context.Context, sqlite.Reader, frame.InstallationID) ([]framevalue.Digest, error) {
	return nil, nil
}

func schemaOwnerStore(t *testing.T, owners ...sqlite.OwnerSchema) (sqlite.Store, framehost.Admission) {
	t.Helper()
	admission := framehost.NewAdmission()
	store, err := sqlite.Open(t.Context(), sqlite.Config{Path: filepath.Join(t.TempDir(), "owners.db"), Admission: admission, Owners: owners})
	testcheck.NoError(t, err)
	t.Cleanup(func() { testcheck.Check(t, store.Close()) })
	return store, admission
}

const (
	ownerRule       = "an owner can write only to the tables that its own statements created"
	declarationRule = "the statements of an owner can create and change only its own tables"
)

func requireSchemaDenied(t *testing.T, err error, rule string) {
	t.Helper()
	var denied *modernc.Error
	if !errors.As(err, &denied) || denied.Code() != sqlite3.SQLITE_AUTH || !strings.Contains(err.Error(), rule) {
		t.Fatalf("expected a refusal because %s, got %v", rule, err)
	}
}

func TestBusinessOwnerCannotEraseExecutionProtection(t *testing.T) {
	store, admission := schemaOwnerStore(t, sqlite.OwnerSchema{ID: "documents", References: noSchemaReferences})
	owner, err := store.Owner("documents")
	testcheck.NoError(t, err)
	source := frame.UnitRef{InstallationID: "provider", Release: framevalue.Hash(nil), UnitID: "main"}
	units := []framehost.UnitBinding{{Source: source, Configuration: framevalue.Hash(nil)}}
	_, err = store.RecordAttempt(t.Context(), framehost.Attempt{ID: "running", Epoch: store.Epoch(), Source: source, Units: units, Realm: "realm", Profile: frame.LocalProcess, Scope: "scope", ScopeGeneration: 1, Generation: 1})
	testcheck.NoError(t, err)
	err = owner.Update(t.Context(), func(ctx context.Context, tx sqlite.Executor) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM frame_attempts`)
		return err
	})
	requireSchemaDenied(t, err, ownerRule)
	dependencies, err := store.ExecutionDependencies(t.Context())
	if err != nil || len(dependencies) != 1 || admission.RecoveryError() != nil {
		t.Fatalf("refusal changed original protection: dependencies=%v error=%v recovery=%v", dependencies, err, admission.RecoveryError())
	}
}

func TestBusinessOwnerCannotReopenSettledSubmission(t *testing.T) {
	store, _ := schemaOwnerStore(t, sqlite.OwnerSchema{ID: "documents", Statements: []string{`CREATE TABLE documents (id TEXT)`}, References: noSchemaReferences})
	owner, err := store.Owner("documents")
	testcheck.NoError(t, err)
	request := []byte("create-document")
	id, err := owner.Prepare(t.Context(), request)
	testcheck.NoError(t, err)
	runs := 0
	mutate := func(ctx context.Context, tx sqlite.Executor) ([]byte, error) {
		runs++
		_, err := tx.ExecContext(ctx, `INSERT INTO documents VALUES ('original')`)
		return []byte("evidence"), err
	}
	_, err = owner.Commit(t.Context(), id, request, mutate)
	testcheck.NoError(t, err)
	err = owner.Update(t.Context(), func(ctx context.Context, tx sqlite.Executor) error {
		_, err := tx.ExecContext(ctx, `UPDATE frame_submissions SET state='prepared', evidence=NULL`)
		return err
	})
	requireSchemaDenied(t, err, ownerRule)
	settlement, err := owner.Commit(t.Context(), id, request, mutate)
	if err != nil || settlement.State != framehost.Committed || runs != 1 {
		t.Fatalf("original conclusion changed: settlement=%+v runs=%d error=%v", settlement, runs, err)
	}
}

func TestSchemaGrantCoversViewsTriggersAndCascades(t *testing.T) {
	store, _ := schemaOwnerStore(t,
		sqlite.OwnerSchema{ID: "a", References: noSchemaReferences, Statements: []string{
			`CREATE TABLE parents (id INTEGER PRIMARY KEY)`,
			`CREATE TABLE documents (id INTEGER PRIMARY KEY AUTOINCREMENT, label TEXT)`,
			`CREATE VIEW document_view AS SELECT id,label FROM documents`,
			`CREATE TRIGGER document_insert INSTEAD OF INSERT ON document_view BEGIN INSERT INTO documents(label) VALUES(NEW.label); END`,
			`CREATE TRIGGER frame_attempts AFTER DELETE ON documents BEGIN DELETE FROM frame_attempts; END`,
			`CREATE VIEW protected_attempts AS SELECT id FROM frame_attempts`,
			`CREATE TRIGGER attempt_delete INSTEAD OF DELETE ON protected_attempts BEGIN DELETE FROM frame_attempts; END`,
			`INSERT INTO parents VALUES(1)`,
		}},
		sqlite.OwnerSchema{ID: "b", References: noSchemaReferences, Statements: []string{
			`CREATE TABLE foreign_rows (id INTEGER PRIMARY KEY AUTOINCREMENT, parent INTEGER REFERENCES parents(id) ON DELETE CASCADE)`,
			`INSERT INTO foreign_rows(parent) VALUES(1)`,
		}},
	)
	owner, err := store.Owner("a")
	testcheck.NoError(t, err)
	var escaped sqlite.Executor
	testcheck.NoError(t, owner.Update(t.Context(), func(ctx context.Context, tx sqlite.Executor) error {
		escaped = tx
		_, err := tx.ExecContext(ctx, `INSERT INTO DOCUMENT_VIEW(label) VALUES('original')`)
		return err
	}))
	_, err = escaped.ExecContext(t.Context(), `DELETE FROM frame_attempts`)
	testcheck.ErrorIs(t, err, sql.ErrTxDone, "schema capability outlived its grant")
	for _, statement := range []string{
		`DELETE FROM documents`,
		`DELETE FROM protected_attempts`,
		`DELETE FROM parents`,
		`INSERT INTO foreign_rows(parent) VALUES(1)`,
		`DELETE FROM sqlite_sequence`,
		`CREATE TABLE extra (id TEXT)`,
		`ALTER TABLE documents ADD COLUMN extra TEXT`,
		`DROP TABLE documents`,
	} {
		t.Run(statement, func(t *testing.T) {
			err := owner.Update(t.Context(), func(ctx context.Context, tx sqlite.Executor) error {
				_, err := tx.ExecContext(ctx, statement)
				return err
			})
			requireSchemaDenied(t, err, ownerRule)
		})
	}
	err = owner.Update(t.Context(), func(ctx context.Context, tx sqlite.Executor) error {
		rows, err := tx.QueryContext(ctx, `DELETE FROM frame_attempts RETURNING id`)
		if rows != nil {
			err = errors.Join(err, rows.Close())
		}
		return err
	})
	requireSchemaDenied(t, err, ownerRule)
	testcheck.NoError(t, store.Read(t.Context(), func(tx sqlite.Reader) error {
		var documents, foreign int
		if err := tx.QueryRowContext(t.Context(), `SELECT (SELECT count(*) FROM documents),(SELECT count(*) FROM foreign_rows)`).Scan(&documents, &foreign); err != nil {
			return err
		}
		if documents != 1 || foreign != 1 {
			t.Errorf("unauthorized effects survived: documents=%d foreign=%d", documents, foreign)
		}
		return nil
	}))
}

func TestSchemaDeclarationCannotChangeAnotherOwnersFacts(t *testing.T) {
	for _, statement := range []string{
		`DELETE FROM frame_attempts`,
		`INSERT INTO frame_owners(id) VALUES('extra')`,
		`DROP TABLE frame_attempts`,
		`CREATE TRIGGER borrowed AFTER INSERT ON frame_attempts BEGIN SELECT 1; END`,
		`CREATE TABLE local (id TEXT); DELETE FROM frame_submissions`,
		`CREATE VIRTUAL TABLE physical_pages USING sqlite_dbpage`,
		`CREATE VIRTUAL TABLE searchable_documents USING fts5(body)`,
	} {
		t.Run(statement, func(t *testing.T) {
			store, err := sqlite.Open(t.Context(), sqlite.Config{
				Path: filepath.Join(t.TempDir(), "invalid.db"), Admission: framehost.NewAdmission(),
				Owners: []sqlite.OwnerSchema{{ID: "documents", Statements: []string{statement}, References: noSchemaReferences}},
			})
			_ = store.Close()
			requireSchemaDenied(t, err, declarationRule)
		})
	}
}

func TestInstallationProjectionUsesItsOriginalSchemaOwner(t *testing.T) {
	for _, allowed := range []bool{true, false} {
		name := "foreign state"
		if allowed {
			name = "own projection"
		}
		t.Run(name, func(t *testing.T) {
			declaration := sqlite.OwnerSchema{ID: "documents", Statements: []string{`CREATE TABLE projections (id TEXT PRIMARY KEY)`}, References: noSchemaReferences}
			declaration.ProjectInstallation = func(ctx context.Context, tx sqlite.Executor, change framehost.InstallationChange) error {
				if !allowed {
					_, err := tx.ExecContext(ctx, `DELETE FROM frame_installations`)
					return err
				}
				_, err := tx.ExecContext(ctx, `INSERT INTO projections VALUES(?)`, change.After.ID)
				return err
			}
			store, _ := schemaOwnerStore(t, declaration)
			host, err := framehost.New(t.Context(), framehost.Config{Authority: store})
			testcheck.NoError(t, err)
			defer host.Close(context.Background())
			plugin, err := frame.Define(frame.Definition{Revision: framevalue.Hash(nil)})
			testcheck.NoError(t, err)
			_, err = host.Install(t.Context(), framehost.InstallationConfig{ID: "plugin", Plugin: plugin})
			if !allowed {
				requireSchemaDenied(t, err, ownerRule)
			} else if err != nil {
				t.Fatal(err)
			}
			records, err := store.Installations(t.Context())
			if err != nil || (len(records) == 1) != allowed {
				t.Fatalf("projection escaped original installation transaction: records=%v error=%v", records, err)
			}
		})
	}
}

type standaloneQuery struct {
	database  sqlite.Database
	ctx       context.Context
	statement string
}

func databaseQuery(ctx context.Context, database sqlite.Database, statement string) standaloneQuery {
	return standaloneQuery{database, ctx, statement}
}

func (q standaloneQuery) Scan(dest ...any) error {
	return q.database.Read(q.ctx, func(reader sqlite.Reader) error {
		return reader.QueryRowContext(q.ctx, q.statement).Scan(dest...)
	})
}

func execDatabase(ctx context.Context, database sqlite.Database, statement string, args ...any) (result sql.Result, err error) {
	err = database.RunInTx(ctx, func(ctx context.Context) error {
		var err error
		result, err = database.Executor(ctx).ExecContext(ctx, statement, args...)
		return err
	})
	return result, err
}
