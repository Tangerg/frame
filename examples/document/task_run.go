package document

import (
	"context"
	"database/sql"
	json "encoding/json/v2"
	"errors"
	"maps"
	"slices"
	"sync"

	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/runtime/sqlite"
	"github.com/Tangerg/frame/sdk/go"
)

var ErrTaskOutcomeUnknown = errors.New("document: original execution outcome is unknown; it will not be replayed")

type TaskRunStatus string

const (
	TaskRunActive         TaskRunStatus = "active"
	TaskSettlementPending TaskRunStatus = "settlement_pending"
	TaskOutcomeUnknown    TaskRunStatus = "outcome_unknown"
)

func (TaskRunStatus) JSONSchemaEnum() []string {
	return []string{string(TaskRunActive), string(TaskSettlementPending), string(TaskOutcomeUnknown)}
}

// A nil conclusion means the outcome is unknown. Only an explicit cancellation
// after exit can settle it without either a result or a failure.
type taskConclusion struct {
	result []byte
	cause  error
}

func (c taskConclusion) state() TaskState {
	switch {
	case c.cause != nil:
		return Failed
	case c.result != nil:
		return Completed
	default:
		return Cancelled
	}
}

func encodeTaskResult(result TaskResult) ([]byte, error) {
	data, err := json.Marshal(result)
	if err != nil {
		return nil, err
	}
	if len(data) > maximumTaskBytes {
		return nil, frame.ErrCapacity
	}
	return data, nil
}

type taskSettlement struct {
	done   chan struct{}
	record taskRecord
	err    error
}

func (s *taskSettlement) committed() bool {
	if s == nil {
		return false
	}
	select {
	case <-s.done:
		return s.err == nil
	default:
		return false
	}
}

// runPhase records who must settle a run's task when its execution exits.
type runPhase uint8

const (
	// runClaimed has not started the task, so nothing awaits settlement.
	runClaimed runPhase = iota
	// runStarted owns the settlement of the task it started.
	runStarted
	// runPublishing handed settlement to the publication it staged.
	runPublishing
)

// Execution exit and durable settlement are separate facts. The original work
// keeps the Store alive while a known result or explicit decision awaits storage.
type taskRun struct {
	app           App
	id            string
	epoch         uint64
	work          frame.Work
	executionDone chan struct{}
	mu            sync.Mutex
	phase         runPhase
	conclusion    *taskConclusion
	settlement    *taskSettlement
}

func (a App) taskRun(id string) *taskRun {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.runs[id]
}

func (a App) claimTaskRun(ctx context.Context, id string) (*taskRun, bool, framehost.ScopeGrant, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if original := a.runs[id]; original != nil {
		return original, false, a.scope, nil
	}
	work, err := a.lifetime.Enter(ctx)
	if err != nil {
		return nil, false, framehost.ScopeGrant{}, err
	}
	run := &taskRun{app: a, id: id, epoch: a.store.Epoch(), work: work, executionDone: make(chan struct{}), phase: runClaimed}
	a.runs[id] = run
	return run, true, a.scope, nil
}

func (r *taskRun) start(ctx context.Context, binding framehost.BindingSnapshot) error {
	err := r.app.owner.Update(ctx, func(ctx context.Context, tx sqlite.Executor) error {
		if err := r.app.host.ValidateBindingUnder(ctx, binding); err != nil {
			return err
		}
		return changedTask(tx.ExecContext(ctx, `UPDATE document_tasks SET state=?,run_epoch=? WHERE id=? AND state=?`, Unsettled, r.epoch, r.id, Queued))
	})
	if err == nil {
		r.enter(runStarted)
	}
	return err
}

func (r *taskRun) enter(phase runPhase) {
	r.mu.Lock()
	r.phase = phase
	r.mu.Unlock()
}

// exit keeps a started run registered until its own settlement commits.
func (r *taskRun) exit() {
	r.mu.Lock()
	released := r.phase != runStarted || r.settlement.committed()
	close(r.executionDone)
	r.mu.Unlock()
	if released {
		r.release()
	}
}

func (r *taskRun) exited() bool {
	select {
	case <-r.executionDone:
		return true
	default:
		return false
	}
}

func (r *taskRun) release() {
	r.app.mu.Lock()
	if r.app.runs[r.id] == r {
		delete(r.app.runs, r.id)
	}
	r.app.mu.Unlock()
	r.work.Finish()
}

func (r *taskRun) observation() (TaskRunStatus, *taskConclusion) {
	if r == nil {
		return TaskOutcomeUnknown, nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.exited() {
		return TaskRunActive, nil
	}
	if r.conclusion == nil {
		return TaskOutcomeUnknown, nil
	}
	return TaskSettlementPending, r.conclusion
}

func (r *taskRun) project(task *Task) error {
	status, conclusion := r.observation()
	task.RunStatus = status
	if conclusion == nil {
		return nil
	}
	task.Failure = frame.Diagnostic(conclusion.cause)
	if conclusion.result != nil {
		return json.Unmarshal(conclusion.result, &task.Result)
	}
	return nil
}

func (r *taskRun) complete(ctx context.Context, result TaskResult, cause error) (Task, error) {
	var data []byte
	if cause == nil {
		data, cause = encodeTaskResult(result)
	}
	conclusion := &taskConclusion{result: data, cause: frame.CaptureError(cause)}
	r.mu.Lock()
	r.conclusion = conclusion
	r.mu.Unlock()
	return r.settledTask(ctx, conclusion.cause)
}

func (r *taskRun) resume(ctx context.Context) (Task, error) {
	r.mu.Lock()
	exited, conclusion := r.exited(), r.conclusion
	r.mu.Unlock()
	if !exited {
		return Task{}, framehost.ErrInUse
	}
	if conclusion == nil {
		task, err := r.app.Task(ctx, r.id)
		return task, errors.Join(ErrTaskOutcomeUnknown, err)
	}
	return r.settledTask(ctx, conclusion.cause)
}

func (r *taskRun) settledTask(ctx context.Context, cause error) (Task, error) {
	record, err := r.settle(ctx)
	if err != nil {
		task, readErr := r.app.Task(ctx, r.id)
		return task, errors.Join(cause, err, readErr)
	}
	task, err := record.observe(r.app.store.ID())
	return task, errors.Join(cause, err)
}

func (r *taskRun) cancel(ctx context.Context) error {
	if err := frame.ContextError(ctx); err != nil {
		return err
	}
	r.mu.Lock()
	if !r.exited() {
		r.mu.Unlock()
		return framehost.ErrInUse
	}
	if r.conclusion == nil {
		r.conclusion = &taskConclusion{}
	}
	r.mu.Unlock()
	_, err := r.settle(ctx)
	return err
}

func (a App) settleTaskRuns(ctx context.Context) error {
	a.mu.Lock()
	runs := slices.Collect(maps.Values(a.runs))
	a.mu.Unlock()
	var joining sync.WaitGroup
	failures := make([]error, len(runs))
	for i, run := range runs {
		joining.Go(func() { failures[i] = run.settleAfterExit(ctx) })
	}
	joining.Wait()
	return errors.Join(failures...)
}

func (r *taskRun) settleAfterExit(ctx context.Context) error {
	if _, err := frame.AwaitCompletion(ctx, r.executionDone); err != nil {
		return err
	}
	r.mu.Lock()
	pending := r.conclusion != nil && !r.settlement.committed()
	r.mu.Unlock()
	if !pending {
		return nil
	}
	_, err := r.settle(ctx)
	return err
}

func (r *taskRun) settle(ctx context.Context) (taskRecord, error) {
	r.mu.Lock()
	if settlement := r.settlement; settlement != nil {
		r.mu.Unlock()
		if _, err := frame.AwaitCompletion(ctx, settlement.done); err != nil {
			return taskRecord{}, err
		}
		return settlement.record, settlement.err
	}
	if err := frame.ContextError(ctx); err != nil {
		r.mu.Unlock()
		return taskRecord{}, err
	}
	settlement := &taskSettlement{done: make(chan struct{})}
	r.settlement = settlement
	conclusion := r.conclusion
	r.mu.Unlock()
	record, err := r.persist(ctx, conclusion)
	r.mu.Lock()
	settlement.record, settlement.err = record, err
	if err != nil {
		r.settlement = nil
	}
	released := err == nil && r.exited()
	close(settlement.done)
	r.mu.Unlock()
	if released {
		r.release()
	}
	return record, err
}

func (r *taskRun) persist(ctx context.Context, conclusion *taskConclusion) (taskRecord, error) {
	record := taskRecord{state: conclusion.state(), epoch: r.epoch, result: conclusion.result, failure: frame.Diagnostic(conclusion.cause)}
	err := r.app.owner.Update(ctx, func(ctx context.Context, tx sqlite.Executor) error {
		if _, err := tx.ExecContext(ctx, `UPDATE document_tasks SET state=?,result=?,failure=? WHERE id=? AND state=? AND run_epoch=?`,
			record.state, record.result, record.failure, r.id, Unsettled, record.epoch); err != nil {
			return err
		}
		// A retry may find the original result already committed. Compare it in
		// SQLite so its complete payload never has to cross back for verification.
		err := tx.QueryRowContext(ctx, `SELECT admission_sequence,definition FROM document_tasks
			WHERE id=? AND run_epoch=? AND state=? AND result IS ? AND failure=?`,
			r.id, record.epoch, record.state, record.result, record.failure).Scan(&record.sequence, &record.definition)
		if errors.Is(err, sql.ErrNoRows) {
			return sqlite.ErrConflict
		}
		return err
	})
	if err != nil {
		return taskRecord{}, err
	}
	return record, nil
}
