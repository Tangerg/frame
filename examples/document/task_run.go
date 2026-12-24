package document

import (
	"context"
	"database/sql"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"

	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/runtime/sqlite"
	"github.com/Tangerg/frame/sdk/go"
)

var (
	ErrTaskRunning        = errors.New("document: the task is running")
	ErrTaskOutcomeUnknown = errors.New("document: the outcome of the task is unknown; cancel it, or run it again if it is publishing")
)

type TaskRunStatus string

const (
	TaskRunActive         TaskRunStatus = "active"
	TaskSettlementPending TaskRunStatus = "settlement_pending"
	TaskOutcomeUnknown    TaskRunStatus = "outcome_unknown"
)

func (TaskRunStatus) JSONSchemaEnum() []string {
	return []string{string(TaskRunActive), string(TaskSettlementPending), string(TaskOutcomeUnknown)}
}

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
		return nil, fmt.Errorf("%w: the result of the task has %d bytes; the limit is %d", frame.ErrCapacity, len(data), maximumTaskBytes)
	}
	return data, nil
}

type runPhase uint8

const (
	runClaimed runPhase = iota
	runStarted
	runSettled
	runPublishing
)

type taskRun struct {
	app           App
	id            string
	epoch         uint64
	work          frame.Work
	executionDone chan struct{}
	mu            sync.Mutex
	phase         runPhase
	conclusion    *taskConclusion
}

func (a App) taskRun(id string) *taskRun {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.runs[id]
}

func (a App) claimTaskRun(ctx context.Context, id string) (*taskRun, bool, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if original := a.runs[id]; original != nil {
		return original, false, nil
	}
	work, err := a.lifetime.Enter(ctx)
	if err != nil {
		return nil, false, err
	}
	run := &taskRun{app: a, id: id, epoch: a.store.Epoch(), work: work, executionDone: make(chan struct{}), phase: runClaimed}
	a.runs[id] = run
	return run, true, nil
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

func (r *taskRun) exit() {
	r.mu.Lock()
	released := r.phase != runStarted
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
	delete(r.app.runs, r.id)
	r.app.mu.Unlock()
	r.work.Finish()
}

func (r *taskRun) owesSettlement() bool {
	if r == nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.phase == runStarted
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
	switch {
	case exited && conclusion != nil:
		return r.settledTask(ctx, conclusion.cause)
	case exited && r.owesSettlement():
		task, err := r.app.Task(ctx, r.id)
		return task, errors.Join(ErrTaskOutcomeUnknown, err)
	default:
		return Task{}, ErrTaskRunning
	}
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
		return ErrTaskRunning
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
	select {
	case <-r.executionDone:
	case <-ctx.Done():
		return frame.ContextError(ctx)
	}
	r.mu.Lock()
	pending := r.phase == runStarted && r.conclusion != nil
	r.mu.Unlock()
	if !pending {
		return nil
	}
	_, err := r.settle(ctx)
	return err
}

func (r *taskRun) settle(ctx context.Context) (taskRecord, error) {
	r.mu.Lock()
	conclusion := r.conclusion
	r.mu.Unlock()
	record := taskRecord{state: conclusion.state(), epoch: r.epoch, result: conclusion.result, failure: frame.Diagnostic(conclusion.cause)}
	err := r.app.owner.Update(ctx, func(ctx context.Context, tx sqlite.Executor) error {
		if _, err := tx.ExecContext(ctx, `UPDATE document_tasks SET state=?,result=?,failure=? WHERE id=? AND state=? AND run_epoch=?`,
			record.state, record.result, record.failure, r.id, Unsettled, record.epoch); err != nil {
			return err
		}
		err := tx.QueryRowContext(ctx, `SELECT admission_sequence,definition FROM document_tasks
			WHERE id=? AND run_epoch=? AND state=?`,
			r.id, record.epoch, record.state).Scan(&record.sequence, &record.definition)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%w: another run has settled the task %s", sqlite.ErrConflict, r.id)
		}
		return err
	})
	if err != nil {
		return taskRecord{}, err
	}
	r.mu.Lock()
	released := r.phase == runStarted && r.exited()
	r.phase = runSettled
	r.mu.Unlock()
	if released {
		r.release()
	}
	return record, nil
}
