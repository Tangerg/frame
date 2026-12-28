package sqlite

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/Tangerg/frame/internal/testcheck"
	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

func BenchmarkSQLiteAuthority(b *testing.B) {
	b.Run("commit-owner-update", func(b *testing.B) {
		ctx := b.Context()
		schema := OwnerSchema{
			ID:         "counter",
			Statements: []string{`CREATE TABLE benchmark_counter (id INTEGER PRIMARY KEY, value INTEGER NOT NULL)`},
			References: func(context.Context, Reader, frame.InstallationID) ([]framevalue.Digest, error) { return nil, nil },
		}
		store, err := Open(ctx, Config{Path: filepath.Join(b.TempDir(), "state.sqlite"), Admission: framehost.NewAdmission(), Owners: []OwnerSchema{schema}})
		testcheck.NoError(b, err)
		defer store.Close()
		owner, err := store.Owner(schema.ID)
		testcheck.NoError(b, err)
		testcheck.NoError(b, owner.Update(ctx, func(ctx context.Context, tx Executor) error {
			_, err := tx.ExecContext(ctx, `INSERT INTO benchmark_counter (id, value) VALUES (1, 0)`)
			return err
		}))
		update := func(ctx context.Context, tx Executor) error {
			_, err := tx.ExecContext(ctx, `UPDATE benchmark_counter SET value = value + 1 WHERE id = 1`)
			return err
		}
		b.ReportAllocs()
		for b.Loop() {
			testcheck.NoError(b, owner.Update(ctx, update))
		}
		var committed int
		if err := store.Read(ctx, func(tx Reader) error {
			return tx.QueryRowContext(ctx, `SELECT value FROM benchmark_counter WHERE id = 1`).Scan(&committed)
		}); err != nil || committed != b.N {
			b.Fatalf("committed %d of %d updates: %v", committed, b.N, err)
		}
	})
	b.Run("reopen-before-serving", func(b *testing.B) {
		path := filepath.Join(b.TempDir(), "state.sqlite")
		open := func() Store {
			b.Helper()
			store, err := Open(b.Context(), Config{Path: path, Admission: framehost.NewAdmission()})
			testcheck.NoError(b, err)
			return store
		}
		store := open()
		epoch := store.Epoch()
		testcheck.NoError(b, store.Close())
		b.ReportAllocs()
		for b.Loop() {
			store := open()
			if store.Epoch() != epoch+1 {
				b.Fatalf("reopen changed original epoch progression: %d after %d", store.Epoch(), epoch)
			}
			epoch = store.Epoch()
			testcheck.NoError(b, store.Close())
		}
	})
}
