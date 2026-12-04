package document

import (
	"bytes"
	"context"
	json "encoding/json/v2"
	"errors"
	"sync"

	"github.com/Tangerg/frame/sdk/go"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	"github.com/Tangerg/frame/sdk/go/sqlite"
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

type taskConclusion struct {
	state   TaskState
	payload []byte
	failure string
	cause   error
}

func concludeTask(result TaskResult, cause error) *taskConclusion {
	conclusion := &taskConclusion{state: Completed}
	if cause == nil {
		conclusion.payload, cause = json.Marshal(result)
		if len(conclusion.payload) > maximumTaskBytes {
			cause = frame.ErrCapacity
		}
	}
	if cause != nil {
		conclusion.state = Failed
		conclusion.payload = nil
		conclusion.failure = cause.Error()
		conclusion.cause = cause
	}
	return conclusion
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
	app           *App
	id            string
	epoch         uint64
	work          frame.Work
	executionDone chan struct{}
	mu            sync.Mutex
	phase         runPhase
	conclusion    *taskConclusion
	settlement    *taskSettlement
}

func (a *App) taskRun(id string) *taskRun {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.runs[id]
}

func (a *App) claimTaskRun(ctx context.Context, id string) (*taskRun, bool, framehost.ScopeGrant, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if original := a.runs[id]; original != nil {
		return original, false, a.scope, nil
	}
	work, err := a.lifetime.Enter(ctx)
	if err != nil {
		return nil, false, framehost.ScopeGrant{}, err
	}
	run := &taskRun{app: a, id: id, epoch: a.Store.Epoch(), work: work, executionDone: make(chan struct{}), phase: runClaimed}
	a.runs[id] = run
	return run, true, a.scope, nil
}

func (r *taskRun) start(ctx context.Context, binding framehost.BindingSnapshot) error {
	err := r.app.owner.Update(ctx, func(ctx context.Context, tx sqlite.Executor) error {
		if err := r.app.Host.ValidateBindingUnder(ctx, binding); err != nil {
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
	task.Failure = conclusion.failure
	if len(conclusion.payload) != 0 {
		return json.Unmarshal(conclusion.payload, &task.Result)
	}
	return nil
}

func (r *taskRun) complete(ctx context.Context, result TaskResult, cause error) (Task, error) {
	conclusion := concludeTask(result, cause)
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
	task, err := record.observe(r.app.Store.ID())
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
		r.conclusion = &taskConclusion{state: Cancelled}
	}
	r.mu.Unlock()
	_, err := r.settle(ctx)
	return err
}

func (a *App) settleTaskRuns(ctx context.Context) error {
	a.mu.Lock()
	runs := make([]*taskRun, 0, len(a.runs))
	for _, run := range a.runs {
		runs = append(runs, run)
	}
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
	pending := r.conclusion != nil && !r.settlement.committed()
	r.mu.Unlock()
	if !pending {
		return nil
	}
	_, err := r.settle(ctx)
	return err
}

func (r *taskRun) settle(ctx context.Context) (taskRecord, error) {
	if err := frame.ContextError(ctx); err != nil {
		return taskRecord{}, err
	}
	r.mu.Lock()
	if settlement := r.settlement; settlement != nil {
		r.mu.Unlock()
		if settlement.committed() {
			return settlement.record, nil
		}
		select {
		case <-settlement.done:
			return settlement.record, settlement.err
		case <-ctx.Done():
			return taskRecord{}, frame.ContextError(ctx)
		}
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
	var record taskRecord
	err := r.app.owner.Update(ctx, func(ctx context.Context, tx sqlite.Executor) error {
		if _, err := tx.ExecContext(ctx, `UPDATE document_tasks SET state=?,result=?,failure=? WHERE id=? AND state=? AND run_epoch=?`,
			conclusion.state, conclusion.payload, conclusion.failure, r.id, Unsettled, r.epoch); err != nil {
			return err
		}
		observed, err := readTaskRecord(ctx, tx, r.id)
		if err != nil {
			return err
		}
		if observed.epoch != r.epoch || observed.state != conclusion.state ||
			!bytes.Equal(observed.result, conclusion.payload) || observed.failure != conclusion.failure {
			return sqlite.ErrConflict
		}
		record = observed
		return nil
	})
	if err != nil {
		return taskRecord{}, err
	}
	return record, nil
}
