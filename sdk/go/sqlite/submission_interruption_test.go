package sqlite_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/Tangerg/frame/internal/testcheck"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	"github.com/Tangerg/frame/sdk/go/sqlite"
	"github.com/Tangerg/frame/sdk/go/value"
)

func submissionInterruptionStore(t *testing.T) (sqlite.Store, sqlite.Owner, framehost.Admission) {
	t.Helper()
	admission := framehost.NewAdmission()
	store, err := sqlite.Open(t.Context(), sqlite.Config{
		Path: filepath.Join(t.TempDir(), "submission-interruption.db"), Admission: admission,
		Owners: []sqlite.OwnerSchema{{
			ID: "tasks", Statements: []string{`CREATE TABLE task_records(id TEXT PRIMARY KEY)`},
			References: func(context.Context, sqlite.Reader, framehost.InstallationID) ([]value.Digest, error) {
				return nil, nil
			},
		}},
	})
	testcheck.NoError(t, err)
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	owner, err := store.Owner("tasks")
	testcheck.NoError(t, err)
	return store, owner, admission
}

func TestSubmissionMutationPanicSettlesTheOriginalRejection(t *testing.T) {
	store, owner, admission := submissionInterruptionStore(t)
	request := []byte("original task")
	id, err := owner.Prepare(t.Context(), request)
	testcheck.NoError(t, err)
	mutations := 0
	cause := errors.New("original mutation interrupted")
	func() {
		defer func() {
			if recovered, _ := recover().(error); !errors.Is(recovered, cause) {
				t.Fatalf("original mutation panic changed: %v", recovered)
			}
		}()
		_, _ = owner.Commit(t.Context(), id, request, func(ctx context.Context, tx sqlite.Executor) ([]byte, error) {
			mutations++
			if _, err := tx.ExecContext(ctx, `INSERT INTO task_records VALUES('original')`); err != nil {
				t.Error(err)
			}
			panic(cause)
		}, nil)
	}()
	settled, err := owner.Settlement(t.Context(), id, request)
	if err != nil || settled.State != framehost.NotCommitted || !settled.Synchronized {
		t.Errorf("abandoned mutation did not settle its original rejection: %+v %v", settled, err)
	}
	var records int
	if err := store.Read(t.Context(), func(tx sqlite.Reader) error {
		return tx.QueryRowContext(t.Context(), `SELECT count(*) FROM task_records`).Scan(&records)
	}); err != nil || records != 0 {
		t.Fatalf("interrupted original write-set did not roll back: count=%d error=%v", records, err)
	}
	if err := admission.RecoveryError(); err != nil {
		t.Fatalf("confirmed rollback retained unknown commit debt: %v", err)
	}
	settled, err = owner.Commit(t.Context(), id, request, func(context.Context, sqlite.Executor) ([]byte, error) {
		mutations++
		return []byte("replacement evidence"), nil
	}, nil)
	if err != nil || settled.State != framehost.NotCommitted || mutations != 1 {
		t.Fatalf("original intent authorized another mutation: calls=%d settlement=%+v error=%v", mutations, settled, err)
	}
}
