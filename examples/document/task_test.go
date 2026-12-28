package document_test

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Tangerg/frame/examples/document"
	"github.com/Tangerg/frame/internal/testcheck"
	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/runtime/retirement"
	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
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
		_, _, err := app.Queue(ctx, id, "hello.md")
		testcheck.NoError(t, err)
	}
	database, err := sql.Open("sqlite", config.Database)
	testcheck.NoError(t, err)
	defer database.Close()
	_, err = database.ExecContext(ctx, `CREATE TRIGGER block_settlement BEFORE UPDATE OF state ON document_tasks WHEN NEW.state='completed' BEGIN SELECT RAISE(ABORT,'settlement unavailable'); END`)
	testcheck.NoError(t, err)
	if pending, err := app.Run(ctx, originalID); err == nil || pending.RunStatus != document.TaskSettlementPending {
		t.Fatalf("the original result did not await settlement: %v, %v", pending.RunStatus, err)
	}
	_, err = database.ExecContext(ctx, `DROP TRIGGER block_settlement`)
	testcheck.NoError(t, err)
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
	testcheck.Await(ctx, t, admitted, "admitted")
	shutdown := &shutdownWait{Context: ctx, waiting: make(chan struct{})}
	closed := make(chan error, 1)
	go func() { closed <- app.Close(shutdown) }()
	testcheck.Await(ctx, t, shutdown.waiting, "shutdown.waiting")
	wait, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	_, err = app.Run(wait, queuedID)
	testcheck.ErrorIs(t, err, frame.ErrClosed, "shutdown waiting for settlement still admitted a new run")
	finish()
	testcheck.NoError(t, <-held)
	testcheck.NoError(t, <-closed)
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
	_, _, err := app.Queue(ctx, id, "hello.md")
	testcheck.NoError(t, err)
	database, err := sql.Open("sqlite", config.Database)
	testcheck.NoError(t, err)
	defer database.Close()
	_, err = database.ExecContext(ctx, `CREATE TRIGGER block_late_settlement BEFORE UPDATE OF state ON document_tasks WHEN NEW.state='completed' BEGIN SELECT RAISE(ABORT,'late settlement unavailable'); END`)
	testcheck.NoError(t, err)
	dropTrigger := func() error {
		_, err := database.ExecContext(ctx, `DROP TRIGGER IF EXISTS block_late_settlement`)
		return err
	}
	defer func() {
		testcheck.Check(t, dropTrigger())
	}()
	ran := make(chan error, 1)
	go func() { _, err := app.Run(ctx, id); ran <- err }()
	testcheck.Await(ctx, t, entered, "entered")
	closing, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	shutdown := &shutdownWait{Context: closing, waiting: make(chan struct{})}
	closed := make(chan error, 1)
	go func() { closed <- app.Close(shutdown) }()
	testcheck.Await(closing, t, shutdown.waiting, "shutdown.waiting")
	unblock()
	if err := <-ran; err == nil || !strings.Contains(err.Error(), "late settlement unavailable") {
		t.Fatalf("original run did not encounter the write failure: %v", err)
	}
	if err := <-closed; !errors.Is(err, frame.ErrUnconfirmedRelease) || !strings.Contains(err.Error(), "late settlement unavailable") {
		t.Fatalf("shutdown lost the original write failure: %v", err)
	}
	testcheck.NoError(t, dropTrigger())
	testcheck.NoError(t, app.Close(ctx))
	var state document.TaskState
	if err := database.QueryRowContext(ctx, `SELECT state FROM document_tasks WHERE id=?`, id).Scan(&state); err != nil || state != document.Completed {
		t.Fatalf("shutdown did not persist the original result: %s, %v", state, err)
	}
}

func TestCloseJoinsTaskSettlementBeforeClosingItsStore(t *testing.T) {
	app, config, ctx := application(t)
	validating := make(chan struct{})
	validator, err := frame.Define(frame.Definition{
		Revision: framevalue.Hash([]byte("task-settlement-validator")),
		Units: []frame.Unit{{
			Declaration: frame.UnitDeclaration{
				ID: "settlement", Profile: frame.NativeGo,
				Exports: []frame.ExportDeclaration{{Name: "settlement", Contract: app.Contracts().Validators.Ref()}},
			},
			Setup: func(context.Context, frame.Setup) ([]frame.ExportValue, error) {
				return []frame.ExportValue{frame.Offer("settlement", app.Contracts().Validators).Value(
					document.ValidatorMetadata{Name: "settlement", Order: 100},
					document.Validator(func(ctx context.Context, _ document.Converted) ([]document.Diagnostic, error) {
						close(validating)
						<-ctx.Done()
						return nil, nil
					}))}, nil
			},
		}},
	})
	testcheck.NoError(t, err)
	_, err = app.Host().Install(ctx, framehost.InstallationConfig{ID: "settlement", Plugin: validator, Enabled: true})
	testcheck.NoError(t, err)
	const taskID = "settlement-before-close"
	_, _, err = app.Queue(ctx, taskID, "hello.md")
	testcheck.NoError(t, err)
	run := make(chan error, 1)
	go func() {
		task, err := app.Run(ctx, taskID)
		if err == nil && (task.State != document.Completed || task.Result == nil) {
			err = errors.New("task did not preserve its original completed result")
		}
		run <- err
	}()
	testcheck.Await(ctx, t, validating, "validating")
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
	testcheck.Await(ctx, t, held, "held")
	closing, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	closeErr := app.Close(closing)
	cancel()
	if !errors.Is(closeErr, frame.ErrUnconfirmedRelease) || !errors.Is(closeErr, context.DeadlineExceeded) {
		t.Errorf("close discarded the outstanding business settlement: %v", closeErr)
	}
	unblock()
	testcheck.NoError(t, <-admitted)
	select {
	case err := <-run:
		if err != nil {
			t.Errorf("original task could not settle: %v", err)
		}
	case <-ctx.Done():
		t.Fatal(context.Cause(ctx))
	}
	testcheck.NoError(t, app.Close(ctx))
	database, err := sql.Open("sqlite", config.Database)
	testcheck.NoError(t, err)
	defer database.Close()
	var state document.TaskState
	testcheck.NoError(t, database.QueryRowContext(ctx, `SELECT state FROM document_tasks WHERE id=?`, taskID).Scan(&state))
	testcheck.Equal(t, state, document.Completed, "shutdown left an already completed task in")
}

func installRunValidator(t *testing.T, app document.App, validate document.Validator) {
	t.Helper()
	installDocumentValidator(t, app, document.ValidatorMetadata{Name: "original-run-validator", Order: 100}, validate)
}

func installDocumentValidator(t *testing.T, app document.App, metadata document.ValidatorMetadata, validate document.Validator) {
	t.Helper()
	const validatorExport = "validator"
	plugin, err := frame.Define(frame.Definition{Revision: framevalue.Hash([]byte(metadata.Name)), Units: []frame.Unit{{
		Declaration: frame.UnitDeclaration{ID: validatorExport, Profile: frame.NativeGo, Exports: []frame.ExportDeclaration{{Name: validatorExport, Contract: app.Contracts().Validators.Ref()}}},
		Setup: func(context.Context, frame.Setup) ([]frame.ExportValue, error) {
			return []frame.ExportValue{frame.Offer(validatorExport, app.Contracts().Validators).Value(metadata, validate)}, nil
		},
	}}})
	testcheck.NoError(t, err)
	_, err = app.Host().Install(t.Context(), framehost.InstallationConfig{ID: frame.InstallationID(metadata.Name), Plugin: plugin, Enabled: true})
	testcheck.NoError(t, err)
}

func TestInterruptedTaskCanBeSettledAfterItsOriginalRunExits(t *testing.T) {
	panicCause := errors.New("validator interrupted")
	app, _, ctx := application(t)
	var calls atomic.Int32
	installRunValidator(t, app, func(context.Context, document.Converted) ([]document.Diagnostic, error) {
		calls.Add(1)
		panic(panicCause)
	})
	const id = "interrupted-task"
	_, _, err := app.Queue(ctx, id, "hello.md")
	testcheck.NoError(t, err)
	done := make(chan struct{})
	recovered := make(chan any, 1)
	go func() {
		defer close(done)
		defer func() { recovered <- recover() }()
		_, _ = app.Run(ctx, id)
	}()
	testcheck.Await(ctx, t, done, "done")
	if got := <-recovered; got != panicCause {
		t.Fatalf("interruption propagation = %v, want %v", got, panicCause)
	}
	task, err := app.Task(ctx, id)
	if err != nil || task.State != document.Unsettled || task.RunStatus != document.TaskOutcomeUnknown {
		t.Fatalf("original execution exit: %+v, %v", task, err)
	}
	if _, err := app.Run(ctx, id); !errors.Is(err, document.ErrTaskOutcomeUnknown) || calls.Load() != 1 {
		t.Fatalf("replayed an unknown outcome: calls=%d, %v", calls.Load(), err)
	}
	closing, cancel := context.WithCancel(ctx)
	cancel()
	testcheck.ErrorIs(t, app.Close(closing), frame.ErrUnconfirmedRelease, "shutdown discarded pending settlement")
	testcheck.ErrorIs(t, app.Cancel(ctx, id), nil, "original run cannot settle after shutdown starts")
	task, err = app.Task(ctx, id)
	if err != nil || task.State != document.Cancelled || task.RunStatus != "" {
		t.Fatalf("explicit cancellation: %+v, %v", task, err)
	}
	testcheck.NoError(t, app.Close(ctx))
}

func TestActiveTaskDoesNotAcceptCancellationAsExitEvidence(t *testing.T) {
	app, _, ctx := application(t)
	entered := make(chan struct{})
	release := make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	t.Cleanup(unblock)
	installRunValidator(t, app, func(context.Context, document.Converted) ([]document.Diagnostic, error) {
		close(entered)
		<-release
		return nil, nil
	})
	const id = "active-task"
	_, _, err := app.Queue(ctx, id, "hello.md")
	testcheck.NoError(t, err)
	done := make(chan error, 1)
	go func() { _, err := app.Run(ctx, id); done <- err }()
	testcheck.Await(ctx, t, entered, "entered")
	task, err := app.Task(ctx, id)
	if err != nil || task.State != document.Unsettled || task.RunStatus != document.TaskRunActive {
		t.Fatalf("active task projection: %+v, %v", task, err)
	}
	testcheck.ErrorIs(t, app.Cancel(ctx, id), document.ErrTaskRunning, "cancel declared an active callback stopped")
	_, err = app.Run(ctx, id)
	testcheck.ErrorIs(t, err, document.ErrTaskRunning, "repeated an active execution")
	unblock()
	select {
	case err := <-done:
		testcheck.NoError(t, err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}

type heldContext struct {
	context.Context
	asked   chan struct{}
	release chan struct{}
	once    sync.Once
}

func (c *heldContext) Err() error {
	c.once.Do(func() {
		close(c.asked)
		<-c.release
	})
	return c.Context.Err()
}

func TestCancelOfAnEndedRunDoesNotSettleItsSuccessor(t *testing.T) {
	app, _, ctx := application(t)
	entered := make(chan struct{})
	finish := make(chan struct{})
	installRunValidator(t, app, func(context.Context, document.Converted) ([]document.Diagnostic, error) {
		close(entered)
		<-finish
		return nil, nil
	})
	const id = "superseded-run"
	_, _, err := app.Queue(ctx, id, "hello.md")
	testcheck.NoError(t, err)
	held, reopen := make(chan struct{}), make(chan struct{})
	gate := make(chan error, 1)
	go func() {
		gate <- app.Host().Admission().Admit(ctx, func(context.Context) error {
			close(held)
			<-reopen
			return nil
		})
	}()
	testcheck.Await(ctx, t, held, "held")
	abandoned, abandon := context.WithCancel(ctx)
	defer abandon()
	attempts := make(chan error, 2)
	for range 2 {
		go func() { _, err := app.Run(abandoned, id); attempts <- err }()
	}
	testcheck.ErrorIs(t, <-attempts, document.ErrTaskRunning, "a closed gate admitted the first run")
	cancelling := &heldContext{Context: ctx, asked: make(chan struct{}), release: make(chan struct{})}
	cancelled := make(chan error, 1)
	go func() { cancelled <- app.Cancel(cancelling, id) }()
	testcheck.Await(ctx, t, cancelling.asked, "cancelling.asked")
	abandon()
	testcheck.ErrorIs(t, <-attempts, context.Canceled, "the first run outlived its caller")
	close(reopen)
	testcheck.NoError(t, <-gate)
	second := make(chan error, 1)
	go func() { _, err := app.Run(ctx, id); second <- err }()
	testcheck.Await(ctx, t, entered, "entered")
	close(cancelling.release)
	testcheck.ErrorIs(t, <-cancelled, document.ErrTaskRunning, "a late cancellation settled an active run")
	close(finish)
	testcheck.NoError(t, <-second)
}

type unprintableValidationFailure struct{}

func (*unprintableValidationFailure) Error() string { panic("validator diagnostic failed") }

func TestTaskRetainsItsKnownConclusionUntilPersistenceRecovers(t *testing.T) {
	businessFailure := errors.New("original validation refused the document")
	for _, scenario := range []struct {
		name   string
		settle string
		cause  error
	}{
		{name: "retry run", settle: "run", cause: nil},
		{name: "explicit cancel", settle: "cancel", cause: nil},
		{name: "retry close", settle: "close", cause: nil},
		{name: "known failure", settle: "run", cause: businessFailure},
		{name: "unprintable failure", settle: "run", cause: &unprintableValidationFailure{}},
		{name: "invalid diagnostic text", settle: "run", cause: errors.New("\xff" + strings.Repeat("界", 1800))},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			app, config, ctx := application(t)
			var calls atomic.Int32
			installRunValidator(t, app, func(context.Context, document.Converted) ([]document.Diagnostic, error) {
				calls.Add(1)
				return nil, scenario.cause
			})
			const id = "settlement-pending"
			_, _, err := app.Queue(ctx, id, "hello.md")
			testcheck.NoError(t, err)
			database, err := sql.Open("sqlite", config.Database)
			testcheck.NoError(t, err)
			defer database.Close()
			_, err = database.ExecContext(ctx, `CREATE TRIGGER refuse_task_settlement BEFORE UPDATE OF state ON document_tasks WHEN NEW.state IN ('completed','failed') BEGIN SELECT RAISE(ABORT,'settlement unavailable'); END`)
			testcheck.NoError(t, err)
			task, err := app.Run(ctx, id)
			if err == nil || task.State != document.Unsettled || task.RunStatus != document.TaskSettlementPending {
				t.Fatalf("known result lost after failed persistence: %+v, %v", task, err)
			}
			if scenario.cause == nil {
				if task.Result == nil || task.Result.Converted.Title != "Original" {
					t.Fatalf("known result changed: %+v", task)
				}
			} else if !errors.Is(err, scenario.cause) || task.Failure == "" || task.Failure != frame.Diagnostic(scenario.cause) || task.Result != nil {
				t.Fatalf("known failure changed: %+v, %v", task, err)
			}
			detail := task.Failure
			closing, cancel := context.WithCancel(ctx)
			cancel()
			testcheck.ErrorIs(t, app.Close(closing), frame.ErrUnconfirmedRelease, "shutdown discarded the known result")
			_, err = database.ExecContext(ctx, `DROP TRIGGER refuse_task_settlement`)
			testcheck.NoError(t, err)
			testcheck.NoError(t, os.WriteFile(filepath.Join(config.DocumentsDirectory, "hello.md"), []byte("# Changed after original execution"), 0o600))
			switch scenario.settle {
			case "run":
				task, err = app.Run(ctx, id)
				stored, readErr := app.Task(ctx, id)
				if readErr != nil || stored.Failure != detail || !reflect.DeepEqual(task, stored) {
					t.Fatalf("retried settlement did not return the committed task: %+v, observed %+v (%v)", task, stored, readErr)
				}
			case "cancel":
				err = app.Cancel(ctx, id)
			case "close":
				err = app.Close(ctx)
			}
			testcheck.ErrorIs(t, err, scenario.cause, "could not settle original result after shutdown began")
			var state document.TaskState
			var result []byte
			testcheck.NoError(t, database.QueryRowContext(ctx, `SELECT state,result FROM document_tasks WHERE id=?`, id).Scan(&state, &result))
			want := document.Completed
			if scenario.cause != nil {
				want = document.Failed
			}
			if state != want || (len(result) != 0) != (scenario.cause == nil) || calls.Load() != 1 {
				t.Fatalf("original result replaced or execution replayed: state=%s, result=%s, calls=%d", state, result, calls.Load())
			}
		})
	}
}

func TestRecoveredUnsettledTaskRequiresAnExplicitDecision(t *testing.T) {
	app, config, ctx := application(t)
	const id = "recovered-unsettled"
	_, _, err := app.Queue(ctx, id, "hello.md")
	testcheck.NoError(t, err)
	database, err := sql.Open("sqlite", config.Database)
	testcheck.NoError(t, err)
	defer database.Close()
	_, err = database.ExecContext(ctx, `UPDATE document_tasks SET state=?,run_epoch=? WHERE id=?`, document.Unsettled, app.Store().Epoch(), id)
	testcheck.NoError(t, err)
	testcheck.NoError(t, app.Close(ctx))
	restored, err := document.Open(ctx, config)
	testcheck.NoError(t, err)
	defer restored.Close(context.Background())
	task, err := restored.Run(ctx, id)
	if !errors.Is(err, document.ErrTaskOutcomeUnknown) || task.State != document.Unsettled || task.RunStatus != document.TaskOutcomeUnknown {
		t.Fatalf("recovered task replayed or acquired a result: %+v, %v", task, err)
	}
	testcheck.ErrorIs(t, restored.Cancel(ctx, id), nil, "recovered original task could not be explicitly settled")
}

func TestInterruptedConverterReadinessKeepsTheCommitAndAllowsAnotherProbe(t *testing.T) {
	for _, tc := range []struct {
		name      string
		interrupt func()
		want      error
	}{
		{"exit", runtime.Goexit, frame.ErrCallbackExited},
		{"panic", func() { panic("validator interrupted") }, frame.ErrCallbackPanic},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app, _, ctx := application(t)
			var attempts atomic.Int32
			installRunValidator(t, app, func(context.Context, document.Converted) ([]document.Diagnostic, error) {
				if attempts.Add(1) == 1 {
					tc.interrupt()
				}
				return nil, nil
			})
			failed := beginUpdate(ctx, t, app, "interrupted", "2", document.ConverterFailed)
			if failed.Commit != framehost.Committed || failed.Readiness != nil || !strings.Contains(failed.Failure, tc.want.Error()) {
				t.Fatalf("lost committed installation or probe failure: %+v", failed)
			}
			_, _, err := app.Queue(ctx, "premature", "hello.md")
			testcheck.ErrorIs(t, err, document.ErrConverterUpdating, "admitted work before readiness")
			ready := beginUpdate(ctx, t, app, "retry", "2", document.ConverterReady)
			if ready.Release != failed.Release || ready.Readiness == nil || attempts.Load() != 2 {
				t.Fatalf("did not verify the installed revision: %+v", ready)
			}
			_, _, err = app.Queue(ctx, "verified", "hello.md")
			testcheck.NoError(t, err)
		})
	}
}

func TestConverterUpdateKeepsOriginalTaskInstanceAndSettlement(t *testing.T) {
	app, _, ctx := application(t)
	cleanupStarted, cleanupRelease := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(cleanupRelease) })
	t.Cleanup(unblock)
	var consumerID string
	plugin, err := frame.Define(frame.Definition{
		Revision: framevalue.Hash([]byte("document-update-consumer")),
		Units: []frame.Unit{{
			Declaration: frame.UnitDeclaration{
				ID: "consumer", Profile: frame.NativeGo,
				Imports: []frame.ImportDeclaration{{Slot: "converter", Contract: app.Contracts().Converters.Ref()}},
			},
			Setup: func(_ context.Context, setup frame.Setup) ([]frame.ExportValue, error) {
				consumerID = setup.InstanceID()
				_, err := setup.Cleanup("consumer connection", func() error {
					close(cleanupStarted)
					<-cleanupRelease
					return nil
				})
				return nil, err
			},
		}},
	})
	testcheck.NoError(t, err)
	consumer, err := app.Host().Install(ctx, framehost.InstallationConfig{ID: "dependent", Plugin: plugin, Enabled: true})
	testcheck.NoError(t, err)
	dependent, err := app.Host().Plan(ctx, framehost.PlanRequest{UnitRoots: []frame.UnitRef{consumer.Unit("consumer")}})
	testcheck.NoError(t, err)
	_, err = app.Host().Activate(ctx, dependent)
	testcheck.NoError(t, err)
	_, _, err = app.Queue(ctx, "retained", "hello.md")
	testcheck.NoError(t, err)
	const id = "converter-update"
	blocked := beginUpdate(ctx, t, app, id, "2", document.ConverterBlocked)
	if len(blocked.BlockingTasks) != 1 || blocked.BlockingTasks[0].ID != "retained" ||
		!slices.ContainsFunc(blocked.Diagnostics.Instances, func(instance retirement.Instance) bool {
			return slices.Contains(instance.ConsumerInstances, consumerID)
		}) {
		t.Fatalf("status lost the original task or consumer: %+v", blocked)
	}
	_, _, err = app.Queue(ctx, "during-drain", "hello.md")
	testcheck.ErrorIs(t, err, document.ErrConverterUpdating, "a new task extended the drain")
	if repeated, err := app.BeginConverterUpdate(ctx, document.ConverterUpdateRequest{ID: id, Revision: "2", Path: "hello.md"}); err != nil ||
		repeated.Phase != document.ConverterBlocked {
		t.Fatalf("reobserving begin retried the original change: %+v %v", repeated, err)
	}
	_, err = app.BeginConverterUpdate(ctx, document.ConverterUpdateRequest{ID: id, Revision: "1", Path: "hello.md"})
	testcheck.ErrorIs(t, err, document.ErrIDTaken, "same ID changed its original request")
	task, err := app.Run(ctx, "retained")
	if err != nil || task.State != document.Completed {
		t.Fatalf("could not settle the original task: %+v %v", task, err)
	}
	installation, ok := app.Host().Installation("converter")
	if !ok {
		t.Fatal("converter installation is missing")
	}
	grant, err := app.Host().Admission().OpenScope(ctx, "external-use")
	testcheck.NoError(t, err)
	external, err := app.Host().Plan(ctx, framehost.PlanRequest{Realm: "external-realm", UnitRoots: []frame.UnitRef{installation.Unit("converter")}})
	testcheck.NoError(t, err)
	use, err := app.Host().Acquire(ctx, external, framehost.UseConfig{
		Owner: frame.NewLifetime(ctx), Scope: grant, ExecutionID: "original-execution",
	})
	testcheck.NoError(t, err)
	proof, err := use.Close(ctx)
	if err != nil || !proof.Released {
		t.Fatalf("original durable Use did not settle: %+v %v", proof, err)
	}
	_, err = app.ContinueConverterUpdate(ctx, id)
	testcheck.NoError(t, err)
	testcheck.Await(ctx, t, cleanupStarted, "cleanupStarted")
	draining := waitConverterUpdate(ctx, t, app, id, document.ConverterRetiring)
	if draining.Commit != framehost.Committed || draining.Readiness != nil ||
		!slices.Contains(draining.OriginalInstances, consumerID) || slices.Contains(draining.RetiredInstances, consumerID) ||
		!slices.ContainsFunc(draining.Diagnostics.Instances, func(instance retirement.Instance) bool {
			return instance.ID == consumerID && instance.Close != nil && slices.Contains(instance.Close.Pending, "consumer connection")
		}) {
		t.Fatalf("the original live cleanup was reported as settled: %+v", draining)
	}
	_, _, err = app.Queue(ctx, "premature", "hello.md")
	testcheck.ErrorIs(t, err, document.ErrConverterUpdating, "a task selected the replacement before readiness")
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	failedRead, err := app.ConverterUpdate(canceled, id)
	if err != nil || len(failedRead.Diagnostics.Errors) == 0 || failedRead.Phase != document.ConverterRetiring ||
		app.Host().Admission().RecoveryError() != nil {
		t.Fatalf("a failed observation changed the original update: %+v %v", failedRead, err)
	}
	unblock()
	ready := waitConverterUpdate(ctx, t, app, id, document.ConverterReady)
	if len(ready.OriginalInstances) != 2 || !slices.Equal(ready.RetiredInstances, ready.OriginalInstances) ||
		ready.Readiness == nil || ready.Readiness.Title != "Original" || ready.Readiness.Source != task.Definition.Source ||
		!slices.Equal(ready.TaskSettlements, []document.TaskSettlement{{ID: "retained", State: document.Completed}}) ||
		!slices.ContainsFunc(ready.Diagnostics.Uses, func(record retirement.Use) bool {
			return record.ID == use.ID() && record.Protection != nil && record.Protection.HostRelease != nil &&
				record.Protection.HostRelease.CloseID == proof.ID
		}) {
		t.Fatalf("status lost retirement, settlement or the real query: %+v", ready)
	}
}

func TestConverterUpdateShowsReleasedUseWithFailedSettlement(t *testing.T) {
	app, config, ctx := application(t)
	installation, ok := app.Host().Installation("converter")
	if !ok {
		t.Fatal("converter installation is missing")
	}
	grant, err := app.Host().Admission().OpenScope(ctx, "protected-use")
	testcheck.NoError(t, err)
	plan, err := app.Host().Plan(ctx, framehost.PlanRequest{Realm: "original-realm", UnitRoots: []frame.UnitRef{installation.Unit("converter")}})
	testcheck.NoError(t, err)
	use, err := app.Host().Acquire(ctx, plan, framehost.UseConfig{
		Owner: frame.NewLifetime(ctx), Scope: grant, ExecutionID: "original-execution",
	})
	testcheck.NoError(t, err)
	const id = "blocked-by-protected-use"
	blocked := beginUpdate(ctx, t, app, id, "2", document.ConverterBlocked)
	if len(blocked.Diagnostics.Uses) != 1 || blocked.Diagnostics.Uses[0].ID != use.ID() ||
		blocked.Diagnostics.Uses[0].Host == nil || blocked.Diagnostics.Uses[0].Host.Close != nil {
		t.Fatalf("original active Use was not observed: %+v", blocked.Diagnostics)
	}
	db, err := sql.Open("sqlite", config.Database)
	testcheck.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	const settlementError = "settlement write unavailable"
	_, err = db.ExecContext(ctx, `CREATE TRIGGER fail_use_settlement BEFORE UPDATE ON frame_use_approvals BEGIN SELECT RAISE(ABORT,'`+settlementError+`'); END`)
	testcheck.NoError(t, err)
	t.Cleanup(func() { _, _ = db.Exec(`DROP TRIGGER IF EXISTS fail_use_settlement`) })
	exit, err := use.Close(ctx)
	if err == nil || exit.Released || !strings.Contains(err.Error(), settlementError) {
		t.Fatalf("the original durable settlement did not fail: %+v %v", exit, err)
	}
	failed := waitConverterUpdate(ctx, t, app, id, document.ConverterBlocked)
	if len(failed.Diagnostics.Uses) != 1 {
		t.Fatalf("original Use was lost: %+v", failed.Diagnostics)
	}
	original := failed.Diagnostics.Uses[0]
	if original.ID != use.ID() || original.Host == nil || original.Host.Close == nil ||
		!original.Host.Close.Released || original.Host.Close.ID != exit.ID ||
		!strings.Contains(original.Host.SettlementError, settlementError) ||
		original.Protection == nil || original.Protection.HostRelease != nil {
		t.Fatalf("physical release was confused with durable settlement: %+v", original)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	partial, err := app.ConverterUpdate(canceled, id)
	if err != nil || len(partial.Diagnostics.Errors) == 0 || len(partial.Diagnostics.Uses) != 1 ||
		partial.Diagnostics.Uses[0].Protection != nil || !reflect.DeepEqual(partial.Diagnostics.Uses[0].Host, original.Host) {
		t.Fatalf("an unavailable durable read hid the original Host facts: %+v %v", partial.Diagnostics, err)
	}
	_, err = db.ExecContext(ctx, `DROP TRIGGER fail_use_settlement`)
	testcheck.NoError(t, err)
	if settled, err := use.Close(ctx); err != nil || !settled.Released || settled.ID != exit.ID {
		t.Fatalf("could not settle the original close: %+v %v", settled, err)
	}
	final := waitConverterUpdate(ctx, t, app, id, document.ConverterBlocked)
	if len(final.Diagnostics.Uses) != 1 || final.Diagnostics.Uses[0].ID != use.ID() || final.Diagnostics.Uses[0].Host != nil ||
		final.Diagnostics.Uses[0].Protection == nil || final.Diagnostics.Uses[0].Protection.HostRelease == nil ||
		final.Diagnostics.Uses[0].Protection.HostRelease.CloseID != exit.ID {
		t.Fatalf("the same update lost the original settlement: %+v", final.Diagnostics)
	}
}

func TestConverterContinuationKeepsItsOriginalExpectedRecord(t *testing.T) {
	app, _, ctx := application(t)
	_, _, err := app.Queue(ctx, "retained", "hello.md")
	testcheck.NoError(t, err)
	blocked := beginUpdate(ctx, t, app, "stale-update", "2", document.ConverterBlocked)
	testcheck.NoError(t, app.Cancel(ctx, "retained"))
	testcheck.NoError(t, app.Host().Disable(ctx, "converter", nil))
	_, err = app.ContinueConverterUpdate(ctx, blocked.ID)
	testcheck.NoError(t, err)
	failed := waitConverterUpdate(ctx, t, app, blocked.ID, document.ConverterFailed)
	current, ok := app.Host().Installation("converter")
	if !ok || current.Enabled || failed.Commit != framehost.NotCommitted || len(failed.OriginalInstances) != 0 || failed.Readiness != nil {
		t.Fatalf("continuation replaced its original expected record: %+v %+v", current, failed)
	}
}

func beginUpdate(ctx context.Context, t *testing.T, app document.App, id string, revision document.ConverterRevision, phase document.ConverterUpdatePhase) document.ConverterUpdateView {
	t.Helper()
	_, err := app.BeginConverterUpdate(ctx, document.ConverterUpdateRequest{ID: id, Revision: revision, Path: "hello.md"})
	testcheck.NoError(t, err)
	return waitConverterUpdate(ctx, t, app, id, phase)
}

func waitConverterUpdate(ctx context.Context, t *testing.T, app document.App, id string, phase document.ConverterUpdatePhase) document.ConverterUpdateView {
	t.Helper()
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	for {
		update, err := app.ConverterUpdate(ctx, id)
		testcheck.NoError(t, err)
		if update.Phase == phase {
			return update
		}
		if update.Phase == document.ConverterFailed || update.Phase == document.ConverterReady {
			t.Fatalf("converter update reached %s while waiting for %s: %+v", update.Phase, phase, update)
		}
		select {
		case <-ticker.C:
		case <-ctx.Done():
			t.Fatalf("converter update remained %s while waiting for %s: %+v", update.Phase, phase, update)
		}
	}
}
