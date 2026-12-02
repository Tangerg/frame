package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Tangerg/frame"
)

func TestStandaloneCloseJoinsAdmittedTransaction(t *testing.T) {
	database, err := OpenSchema(t.Context(), ":memory:", []string{`CREATE TABLE facts (value TEXT)`})
	if err != nil {
		t.Fatal(err)
	}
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
	if err := database.RunReadSnapshot(t.Context(), func(context.Context) error { t.Error("new read entered closing database"); return nil }); !errors.Is(err, frame.ErrClosed) {
		t.Errorf("closing admission: %v", err)
	}
	select {
	case err := <-closing:
		close(release)
		<-finished
		t.Fatalf("close bypassed original transaction: %v", err)
	default:
	}
	close(release)
	if err := <-finished; err != nil {
		t.Fatal(err)
	}
	if err := <-closing; err != nil {
		t.Fatal(err)
	}
}

func TestStandaloneConnectionRequiresOriginalTransaction(t *testing.T) {
	database, err := OpenSchema(t.Context(), ":memory:", []string{`CREATE TABLE facts (value TEXT)`})
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	if _, err := database.Executor(t.Context()).ExecContext(t.Context(), `INSERT INTO facts VALUES ('outside')`); !errors.Is(err, sql.ErrTxDone) {
		t.Fatalf("unscoped executor admitted work: %v", err)
	}
}

func TestDatabaseCopiesJoinTheOriginalTransaction(t *testing.T) {
	database, err := OpenSchema(t.Context(), ":memory:", []string{`CREATE TABLE facts (value TEXT)`})
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	duplicate := database
	if err := database.RunInTx(t.Context(), func(ctx context.Context) error {
		return duplicate.RunInTx(ctx, func(ctx context.Context) error {
			_, err := duplicate.Executor(ctx).ExecContext(ctx, `INSERT INTO facts VALUES ('original')`)
			return err
		})
	}); err != nil {
		t.Fatal(err)
	}
	if err := duplicate.Close(); err != nil {
		t.Fatal(err)
	}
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
	if err != nil {
		t.Fatal(err)
	}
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
	if err := replacement.RunInTx(t.Context(), func(ctx context.Context) error {
		_, err := replacement.Executor(ctx).ExecContext(ctx, `INSERT INTO facts VALUES ('replacement')`)
		return err
	}); err != nil {
		t.Fatalf("original commit sealed an unrelated database: %v", err)
	}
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
	if err := <-queued; !errors.Is(err, frame.ErrClosed) {
		t.Fatalf("queued transaction was not fenced: %v", err)
	}
	if !fencedBeforeClose.Load() {
		t.Fatal("original connection was released before admission was fenced")
	}
}

func TestStandaloneRollbackPreservesCallbackAndCancellationCauses(t *testing.T) {
	database, err := OpenSchema(t.Context(), ":memory:", []string{`CREATE TABLE facts (value TEXT)`})
	if err != nil {
		t.Fatal(err)
	}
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

func TestStandaloneRejectsNilCallbacksAtNestedBoundary(t *testing.T) {
	database, err := OpenSchema(t.Context(), ":memory:", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	if err := database.RunInTx(t.Context(), func(ctx context.Context) error {
		for _, err := range []error{database.RunInTx(ctx, nil), database.RunReadSnapshot(ctx, nil), database.RunIndependentTx(ctx, nil)} {
			if !errors.Is(err, frame.ErrInvalid) {
				t.Fatalf("nil callback was admitted: %v", err)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func (d *databaseOwner) isClosing() bool {
	d.lifecycleMu.Lock()
	defer d.lifecycleMu.Unlock()
	return d.closing
}
