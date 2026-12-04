package sqlite_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go/sqlite"
)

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
