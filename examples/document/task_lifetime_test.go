package document_test

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Tangerg/frame/examples/document"
	"github.com/Tangerg/frame/sdk/go"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	"github.com/Tangerg/frame/sdk/go/value"
)

type shutdownWait struct {
	context.Context
	waiting chan struct{}
	observe sync.Once
}

func (w *shutdownWait) Done() <-chan struct{} {
	w.observe.Do(func() { close(w.waiting) })
	return w.Context.Done()
}

func TestCloseSealsNewTaskAdmissionBeforeWaitingForSettlement(t *testing.T) {
	app, config, ctx := application(t)
	const originalID = "pending-settlement"
	const queuedID = "unstarted-task"
	for _, id := range []string{originalID, queuedID} {
		if _, _, err := app.Queue(ctx, id, "hello.md"); err != nil {
			t.Fatal(err)
		}
	}
	database, err := sql.Open("sqlite", config.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	if _, err := database.ExecContext(ctx, `CREATE TRIGGER block_settlement BEFORE UPDATE OF state ON document_tasks WHEN NEW.state='completed' BEGIN SELECT RAISE(ABORT,'settlement unavailable'); END`); err != nil {
		t.Fatal(err)
	}
	if pending, err := app.Run(ctx, originalID); err == nil || pending.RunStatus != document.TaskSettlementPending {
		t.Fatalf("the original result did not await settlement: %v, %v", pending.RunStatus, err)
	}
	if _, err := database.ExecContext(ctx, `DROP TRIGGER block_settlement`); err != nil {
		t.Fatal(err)
	}
	admitted := make(chan struct{})
	release := make(chan struct{})
	finish := sync.OnceFunc(func() { close(release) })
	defer finish()
	held := make(chan error, 1)
	go func() {
		held <- app.Host().Admission().Admit(ctx, func(context.Context) error {
			close(admitted)
			<-release
			return nil
		})
	}()
	select {
	case <-admitted:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	shutdown := &shutdownWait{Context: ctx, waiting: make(chan struct{})}
	closed := make(chan error, 1)
	go func() { closed <- app.Close(shutdown) }()
	select {
	case <-shutdown.waiting:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	wait, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	if _, err := app.Run(wait, queuedID); !errors.Is(err, frame.ErrClosed) {
		t.Errorf("shutdown waiting for settlement still admitted a new run: %v", err)
	}
	finish()
	if err := <-held; err != nil {
		t.Fatal(err)
	}
	if err := <-closed; err != nil {
		t.Fatal(err)
	}
	var state document.TaskState
	if err := database.QueryRowContext(ctx, `SELECT state FROM document_tasks WHERE id=?`, originalID).Scan(&state); err != nil || state != document.Completed {
		t.Fatalf("shutdown lost the original result: %s, %v", state, err)
	}
}

func TestCloseObservesSettlementFailureAfterAnActiveRunExits(t *testing.T) {
	app, config, ctx := application(t)
	entered := make(chan struct{})
	allowExit := make(chan struct{})
	unblock := sync.OnceFunc(func() { close(allowExit) })
	defer unblock()
	installRunValidator(t, app, func(context.Context, document.Converted) ([]document.Diagnostic, error) {
		close(entered)
		<-allowExit
		return nil, nil
	})
	const id = "settlement-after-shutdown"
	if _, _, err := app.Queue(ctx, id, "hello.md"); err != nil {
		t.Fatal(err)
	}
	database, err := sql.Open("sqlite", config.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	if _, err := database.ExecContext(ctx, `CREATE TRIGGER block_late_settlement BEFORE UPDATE OF state ON document_tasks WHEN NEW.state='completed' BEGIN SELECT RAISE(ABORT,'late settlement unavailable'); END`); err != nil {
		t.Fatal(err)
	}
	dropTrigger := func() error {
		_, err := database.ExecContext(ctx, `DROP TRIGGER IF EXISTS block_late_settlement`)
		return err
	}
	defer func() {
		if err := dropTrigger(); err != nil {
			t.Error(err)
		}
	}()
	ran := make(chan error, 1)
	go func() { _, err := app.Run(ctx, id); ran <- err }()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	closing, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	shutdown := &shutdownWait{Context: closing, waiting: make(chan struct{})}
	closed := make(chan error, 1)
	go func() { closed <- app.Close(shutdown) }()
	select {
	case <-shutdown.waiting:
	case <-closing.Done():
		t.Fatal(closing.Err())
	}
	unblock()
	if err := <-ran; err == nil || !strings.Contains(err.Error(), "late settlement unavailable") {
		t.Fatalf("original run did not encounter the write failure: %v", err)
	}
	if err := <-closed; !errors.Is(err, frame.ErrUnconfirmedRelease) || !strings.Contains(err.Error(), "late settlement unavailable") {
		t.Fatalf("shutdown lost the original write failure: %v", err)
	}
	if err := dropTrigger(); err != nil {
		t.Fatal(err)
	}
	if err := app.Close(ctx); err != nil {
		t.Fatal(err)
	}
	var state document.TaskState
	if err := database.QueryRowContext(ctx, `SELECT state FROM document_tasks WHERE id=?`, id).Scan(&state); err != nil || state != document.Completed {
		t.Fatalf("shutdown did not persist the original result: %s, %v", state, err)
	}
}

func TestCloseJoinsTaskSettlementBeforeClosingItsStore(t *testing.T) {
	app, config, ctx := application(t)
	validating := make(chan struct{})
	validator, err := framehost.Define(framehost.Definition{
		Revision: value.Hash([]byte("task-settlement-validator")),
		Units: []framehost.Unit{{
			Declaration: framehost.UnitDeclaration{
				ID: "settlement", Profile: framehost.NativeGo,
				Exports: []framehost.ExportDeclaration{{Name: "settlement", Contract: app.Contracts().Validators.Ref()}},
			},
			Setup: func(context.Context, framehost.Setup) ([]framehost.ExportValue, error) {
				return []framehost.ExportValue{framehost.Offer("settlement", app.Contracts().Validators).Value(
					document.ValidatorMetadata{Name: "settlement", Order: 100},
					document.Validator(func(ctx context.Context, _ document.Converted) ([]document.Diagnostic, error) {
						close(validating)
						<-ctx.Done()
						return nil, nil
					}))}, nil
			},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := app.Host().Install(ctx, framehost.InstallationConfig{ID: "settlement", Plugin: validator, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	const taskID = "settlement-before-close"
	if _, _, err := app.Queue(ctx, taskID, "hello.md"); err != nil {
		t.Fatal(err)
	}
	run := make(chan error, 1)
	go func() {
		task, err := app.Run(ctx, taskID)
		if err == nil && (task.State != document.Completed || task.Result == nil) {
			err = errors.New("task did not preserve its original completed result")
		}
		run <- err
	}()
	select {
	case <-validating:
	case <-ctx.Done():
		t.Fatal(context.Cause(ctx))
	}
	held := make(chan struct{})
	release := make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	t.Cleanup(unblock)
	admitted := make(chan error, 1)
	go func() {
		admitted <- app.Host().Admission().Admit(ctx, func(context.Context) error {
			close(held)
			<-release
			return nil
		})
	}()
	select {
	case <-held:
	case <-ctx.Done():
		t.Fatal(context.Cause(ctx))
	}
	closing, cancel := context.WithTimeout(ctx, time.Second)
	closeErr := app.Close(closing)
	cancel()
	if !errors.Is(closeErr, frame.ErrUnconfirmedRelease) || !errors.Is(closeErr, context.DeadlineExceeded) {
		t.Errorf("close discarded the outstanding business settlement: %v", closeErr)
	}
	unblock()
	if err := <-admitted; err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-run:
		if err != nil {
			t.Errorf("original task could not settle: %v", err)
		}
	case <-ctx.Done():
		t.Fatal(context.Cause(ctx))
	}
	if err := app.Close(ctx); err != nil {
		t.Fatal(err)
	}
	database, err := sql.Open("sqlite", config.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	var state document.TaskState
	if err := database.QueryRowContext(ctx, `SELECT state FROM document_tasks WHERE id=?`, taskID).Scan(&state); err != nil {
		t.Fatal(err)
	}
	if state != document.Completed {
		t.Fatalf("shutdown left an already completed task in %q", state)
	}
}
