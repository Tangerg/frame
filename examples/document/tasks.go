package document

import (
	"cmp"
	"context"
	"crypto/rand"
	"database/sql"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"slices"
	"strings"

	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/runtime/sqlite"
	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
	"github.com/samber/lo"
)

const maximumTaskBytes = 32 << 20
const maximumConvertedHTMLBytes = 8 << 20
const taskOwnerID = "document.tasks"
const taskPolicy = "documents.convert-and-validate/1"

type TaskState string

const (
	Queued     TaskState = "queued"
	Unsettled  TaskState = "unsettled"
	Publishing TaskState = "publishing"
	Completed  TaskState = "completed"
	Failed     TaskState = "failed"
	Cancelled  TaskState = "cancelled"
)

func (state TaskState) terminal() bool {
	return state == Completed || state == Failed || state == Cancelled
}

func (state TaskState) awaitingRunSettlement() bool {
	return state == Unsettled || state == Publishing
}

func (TaskState) JSONSchemaEnum() []string {
	return []string{string(Queued), string(Unsettled), string(Publishing), string(Completed), string(Failed), string(Cancelled)}
}

func taskStateSQL(states []string) string {
	return strings.Join(lo.Map(states, func(state string, _ int) string { return "'" + strings.ReplaceAll(state, "'", "''") + "'" }), ",")
}

type TaskDefinition struct {
	ID          string                    `json:"id"`
	Source      DocumentRef               `json:"source"`
	Policy      string                    `json:"policy"`
	Binding     framehost.BindingSnapshot `json:"binding"`
	Publication *PublicationIntent        `json:"publication,omitempty"`
}

func readTaskDefinition(encoded []byte) (TaskDefinition, error) {
	var definition TaskDefinition
	if err := json.Unmarshal(encoded, &definition); err != nil {
		return TaskDefinition{}, err
	}
	if err := definition.Binding.Validate(); err != nil {
		return TaskDefinition{}, err
	}
	return definition, nil
}

type TaskResult struct {
	Converted   Converted           `json:"converted"`
	Diagnostics []Diagnostic        `json:"diagnostics"`
	Publication *PublicationReceipt `json:"publication,omitempty"`
}
type Task struct {
	Submission sqlite.SubmissionID `json:"submission"`
	Definition TaskDefinition      `json:"definition"`
	State      TaskState           `json:"state"`
	RunStatus  TaskRunStatus       `json:"runStatus,omitempty"`
	RunEpoch   uint64              `json:"runEpoch"`
	Result     *TaskResult         `json:"result,omitempty"`
	Failure    string              `json:"failure,omitempty"`
}

type PreparedTask struct {
	submission sqlite.SubmissionID
	capture    taskCapture
}

func (p *PreparedTask) Submission() sqlite.SubmissionID { return p.submission }

type taskCapture struct {
	request []byte
	plan    framehost.BindingPlan
}

func taskSchema() sqlite.OwnerSchema {
	states := taskStateSQL(TaskState("").JSONSchemaEnum())
	// SQLite assigns the value of an INTEGER primary key by itself, but not
	// of an INT one.
	taskTable := fmt.Sprintf(`CREATE TABLE document_tasks (
		admission_sequence INT PRIMARY KEY CHECK(admission_sequence > 0),
		state TEXT NOT NULL CHECK(state IN (%s)),
		definition BLOB NOT NULL,
		id TEXT GENERATED ALWAYS AS (json_extract(CAST(definition AS TEXT),'$.id')) VIRTUAL NOT NULL UNIQUE,
		run_epoch INTEGER NOT NULL DEFAULT 0 CHECK(run_epoch >= 0),
		result BLOB CHECK(result IS NULL OR json_type(CAST(result AS TEXT),'$.converted') IS 'object'),
		failure TEXT NOT NULL DEFAULT '',
		CHECK(state = '%s' OR (state = '%s') = (run_epoch = 0)),
		CHECK((state IN ('%s','%s')) = (result IS NOT NULL)),
		CHECK(state != '%s' OR (json_type(CAST(definition AS TEXT),'$.publication') IS 'object'
			AND json_type(CAST(result AS TEXT),'$.publication') IS 'object')),
		CHECK(state = '%s' OR failure = '')
	) STRICT`, states, Cancelled, Queued, Publishing, Completed, Publishing, Failed)
	return sqlite.OwnerSchema{ID: taskOwnerID, ReclaimSettledOnCapacity: true, Statements: []string{taskTable, `CREATE TABLE document_bootstrap (singleton INTEGER PRIMARY KEY CHECK(singleton=1))`}, References: func(ctx context.Context, tx sqlite.Reader, id frame.InstallationID) ([]framevalue.Digest, error) {
		tasks, err := retainedTasks(ctx, tx, id)
		if err != nil {
			return nil, err
		}
		return lo.Map(tasks, func(task TaskRetention, _ int) framevalue.Digest { return task.Dependency.Release }), nil
	}}
}

type TaskRetention struct {
	ID         string           `json:"id"`
	State      TaskState        `json:"state"`
	Dependency frame.ReleaseRef `json:"dependency"`
	RunStatus  TaskRunStatus    `json:"runStatus,omitempty"`
}

func retainedTasks(ctx context.Context, tx sqlite.Reader, id frame.InstallationID) ([]TaskRetention, error) {
	states := slices.DeleteFunc(TaskState("").JSONSchemaEnum(), func(name string) bool { return TaskState(name).terminal() })
	rows, err := tx.QueryContext(ctx, `SELECT state,definition FROM document_tasks WHERE state IN (`+taskStateSQL(states)+`) ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var tasks []TaskRetention
	for rows.Next() {
		var encoded []byte
		var state TaskState
		if err := rows.Scan(&state, &encoded); err != nil {
			return nil, err
		}
		definition, err := readTaskDefinition(encoded)
		if err != nil {
			return nil, err
		}
		for _, dependency := range definition.Binding.Dependencies() {
			if dependency.InstallationID == id {
				tasks = append(tasks, TaskRetention{ID: definition.ID, State: state, Dependency: dependency})
			}
		}
	}
	return tasks, rows.Err()
}

func (a App) Reference(ctx context.Context, path string) (DocumentRef, error) {
	record, found := a.host.Installation(fileInstallationID)
	if !found || !record.Enabled {
		return DocumentRef{}, fmt.Errorf("%w: the file reader is not installed or is disabled", framehost.ErrUnavailable)
	}
	root := record.Unit(fileReaderUnitID).Export(fileReadExportName, a.contracts.Files.Ref())
	plan, err := a.host.Plan(ctx, framehost.PlanRequest{Roots: []frame.ExportRef{root}})
	if err != nil {
		return DocumentRef{}, err
	}
	scope, err := a.taskScope()
	if err != nil {
		return DocumentRef{}, err
	}
	var reference DocumentRef
	err = a.host.WithUse(ctx, scope, plan, func(use framehost.Use) error {
		return framehost.BorrowExport(ctx, use, root, func(ctx context.Context, files FileReader) error {
			var err error
			reference, err = files.Reference(ctx, path)
			return err
		})
	})
	return reference, err
}

func (a App) captureTask(ctx context.Context, id string, source DocumentRef) (taskCapture, error) {
	if err := a.allowNewTasks(); err != nil {
		return taskCapture{}, err
	}
	plan, err := a.plan(ctx)
	if err != nil {
		return taskCapture{}, err
	}
	binding, err := plan.Snapshot()
	if err != nil {
		return taskCapture{}, err
	}
	definition := TaskDefinition{ID: id, Source: source, Policy: taskPolicy, Binding: binding}
	if a.publisher != nil {
		definition.Publication = &PublicationIntent{Publisher: a.publisher.Identity(), CommandID: framevalue.Hash([]byte(rand.Text()))}
	}
	request, err := json.Marshal(definition)
	if err != nil {
		return taskCapture{}, err
	}
	return taskCapture{request: request, plan: plan}, nil
}

func (a App) PrepareTask(ctx context.Context, id string, source DocumentRef) (*PreparedTask, error) {
	if err := cmp.Or(frame.ValidateName("task ID", id), source.validate()); err != nil {
		return nil, err
	}
	capture, err := a.captureTask(ctx, id, source)
	if err != nil {
		return nil, err
	}
	var prepared *PreparedTask
	err = a.host.Admission().Admit(ctx, func(admitted context.Context) error {
		var err error
		prepared, err = a.reserveTask(admitted, capture)
		return err
	})
	return prepared, err
}

func (a App) reserveTask(ctx context.Context, capture taskCapture) (*PreparedTask, error) {
	submission, err := a.owner.PrepareUnder(ctx, capture.request)
	if err != nil {
		return nil, err
	}
	return &PreparedTask{submission: submission, capture: capture}, nil
}

var errNoPreparedTask = fmt.Errorf("%w: the PreparedTask is nil", frame.ErrInvalid)

func (a App) CommitTask(ctx context.Context, prepared *PreparedTask) (sqlite.Settlement, error) {
	if prepared == nil {
		return sqlite.Settlement{}, errNoPreparedTask
	}
	var settlement sqlite.Settlement
	err := a.host.Admission().Admit(ctx, func(admitted context.Context) error {
		var err error
		settlement, err = a.commitTask(admitted, prepared)
		return err
	})
	return settlement, err
}

func (a App) commitTask(ctx context.Context, prepared *PreparedTask) (sqlite.Settlement, error) {
	capture := prepared.capture
	return a.owner.CommitUnder(ctx, prepared.submission, capture.request, func(ctx context.Context, tx sqlite.Executor) ([]byte, error) {
		if err := a.allowNewTasks(); err != nil {
			return nil, err
		}
		if _, err := a.host.ValidatePlanUnder(ctx, capture.plan); err != nil {
			return nil, err
		}
		var evidence []byte
		err := tx.QueryRowContext(ctx, `INSERT INTO document_tasks(admission_sequence,definition,state) VALUES(?,?,?) RETURNING id`, prepared.submission.Sequence, capture.request, Queued).Scan(&evidence)
		return evidence, err
	})
}

func (a App) ObserveSubmission(ctx context.Context, prepared *PreparedTask) (sqlite.Settlement, error) {
	if prepared == nil {
		return sqlite.Settlement{}, errNoPreparedTask
	}
	return a.owner.Settlement(ctx, prepared.submission, prepared.capture.request)
}

func (a App) taskForPath(ctx context.Context, id, path string) (Task, error) {
	task, err := a.Task(ctx, id)
	if err == nil && task.Definition.Source.Path != path {
		return Task{}, fmt.Errorf("%w: task %s converts %s", ErrIDTaken, id, task.Definition.Source.Path)
	}
	return task, err
}

func (a App) Queue(ctx context.Context, id, path string) (task Task, submission sqlite.SubmissionID, err error) {
	if err := frame.ValidateName("task ID", id); err != nil {
		return Task{}, sqlite.SubmissionID{}, err
	}
	if original, err := a.taskForPath(ctx, id, path); !errors.Is(err, sql.ErrNoRows) {
		return original, original.Submission, err
	}
	reference, err := a.Reference(ctx, path)
	if err != nil {
		return Task{}, sqlite.SubmissionID{}, err
	}
	capture, err := a.captureTask(ctx, id, reference)
	if err != nil {
		return Task{}, sqlite.SubmissionID{}, err
	}
	err = a.host.Admission().Admit(ctx, func(admitted context.Context) error {
		original, err := a.taskForPath(admitted, id, path)
		if !errors.Is(err, sql.ErrNoRows) {
			task, submission = original, original.Submission
			return err
		}
		prepared, err := a.reserveTask(admitted, capture)
		if err != nil {
			return err
		}
		submission = prepared.Submission()
		settlement, err := a.commitTask(admitted, prepared)
		if err != nil {
			return err
		}
		if settlement.State != framehost.Committed {
			return fmt.Errorf("document: the task is not stored: %s", settlement.State)
		}
		task, err = a.Task(admitted, id)
		return err
	})
	return task, submission, err
}

type taskRecord struct {
	sequence   uint64
	definition []byte
	state      TaskState
	epoch      uint64
	result     []byte
	failure    string
}

const taskRecordColumns = `admission_sequence,definition,state,run_epoch,result,failure`

func readTaskRecord(ctx context.Context, tx sqlite.Reader, id string) (taskRecord, error) {
	return scanTaskRecord(tx.QueryRowContext(ctx, `SELECT `+taskRecordColumns+` FROM document_tasks WHERE id=?`, id))
}

func readTaskState(ctx context.Context, tx sqlite.Reader, id string) (TaskState, error) {
	var state TaskState
	err := tx.QueryRowContext(ctx, `SELECT state FROM document_tasks WHERE id=?`, id).Scan(&state)
	return state, err
}

func scanTaskRecord(row *sqlite.Row) (taskRecord, error) {
	var record taskRecord
	err := row.Scan(&record.sequence, &record.definition, &record.state, &record.epoch, &record.result, &record.failure)
	return record, err
}

func (r taskRecord) observe(storeID string) (Task, error) {
	definition, err := readTaskDefinition(r.definition)
	if err != nil {
		return Task{}, err
	}
	task := Task{
		Submission: sqlite.SubmissionID{Store: storeID, Owner: taskOwnerID, Sequence: r.sequence},
		Definition: definition,
		State:      r.state,
		RunEpoch:   r.epoch,
		Failure:    r.failure,
	}
	if r.state == Completed {
		if err := json.Unmarshal(r.result, &task.Result); err != nil {
			return Task{}, err
		}
	}
	return task, nil
}

func (a App) Task(ctx context.Context, id string) (Task, error) {
	var record taskRecord
	err := a.store.Read(ctx, func(tx sqlite.Reader) error {
		var err error
		record, err = readTaskRecord(ctx, tx, id)
		return err
	})
	if err != nil {
		return Task{}, err
	}
	task, err := record.observe(a.store.ID())
	if err == nil && task.State.awaitingRunSettlement() {
		err = a.taskRun(id).project(&task)
	}
	return task, err
}

func (a App) readQueuedBinding(ctx context.Context, id string, grant framehost.ScopeGrant) (framehost.BindingSnapshot, error) {
	if scope, err := a.taskScope(); err != nil || scope != grant {
		return framehost.BindingSnapshot{}, fmt.Errorf("%w: only the application itself may run a stored task", framehost.ErrFenced)
	}
	task, err := a.Task(ctx, id)
	if err != nil {
		return framehost.BindingSnapshot{}, err
	}
	if task.State != Queued || task.Definition.Policy != taskPolicy {
		return framehost.BindingSnapshot{}, fmt.Errorf("%w: the task %s is not queued, or it has another policy", framehost.ErrUnavailable, id)
	}
	return task.Definition.Binding, nil
}

func (a App) Run(ctx context.Context, id string) (returned Task, returnErr error) {
	run, original, err := a.claimTaskRun(ctx, id)
	if err != nil {
		return Task{}, err
	}
	if !original {
		return run.resume(ctx)
	}
	defer func() {
		run.exit()
		if returned.State.awaitingRunSettlement() {
			returnErr = errors.Join(returnErr, run.project(&returned))
		}
	}()
	ctx = run.work.Context()
	task, err := a.Task(ctx, id)
	if err != nil {
		return Task{}, err
	}
	if task.State.terminal() {
		return task, nil
	}
	if task.State == Publishing {
		return a.recoverPublication(ctx, task)
	}
	if task.State != Queued {
		return task, ErrTaskOutcomeUnknown
	}
	if task.Definition.Policy != taskPolicy {
		return task, fmt.Errorf("document: unknown task policy %q", task.Definition.Policy)
	}
	var publisher Publisher
	if task.Definition.Publication != nil {
		publisher, err = a.publicationAuthority(task)
		if err != nil {
			return task, err
		}
	}
	scope, err := a.taskScope()
	if err != nil {
		return task, err
	}
	use, err := a.host.AcquireRecord(ctx, "", id, framehost.UseConfig{Owner: a.lifetime, Scope: scope})
	if err != nil {
		return task, err
	}
	defer func() {
		_, err := use.Close(context.WithoutCancel(ctx))
		returnErr = errors.Join(returnErr, err)
	}()
	if err := run.start(ctx, task.Definition.Binding); err != nil {
		return task, err
	}
	result, runErr := a.convert(ctx, task.Definition.Source, use)
	finishCtx := context.WithoutCancel(ctx)
	if runErr == nil && publisher != nil && len(result.Diagnostics) != 0 {
		runErr = ErrPublicationRefused
	}
	if runErr == nil && publisher != nil {
		runErr = a.stagePublication(finishCtx, task, run.epoch, result)
		if runErr == nil {
			run.enter(runPublishing)
			return a.dispatchPublication(ctx, task, publisher, result.Converted.HTML)
		}
	}
	return run.complete(finishCtx, result, runErr)
}

func changedTask(result sql.Result, err error) error {
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count != 1 {
		return ErrTaskFinished
	}
	return nil
}

func (a App) convert(ctx context.Context, reference DocumentRef, use framehost.Use) (TaskResult, error) {
	sources := use.Sources()
	if len(sources) == 0 {
		return TaskResult{}, fmt.Errorf("%w: the Use has no converter", framehost.ErrUnavailable)
	}
	if sources[0].Contract != a.contracts.Converters.Ref() {
		return TaskResult{}, fmt.Errorf("%w: the first export of the Use must be a converter, not %s", frame.ErrContractMismatch, sources[0])
	}
	result := TaskResult{Diagnostics: []Diagnostic{}}
	err := framehost.BorrowExport(ctx, use, sources[0], func(ctx context.Context, converter Converter) error {
		var err error
		result.Converted, err = converter(ctx, reference)
		return err
	})
	if err != nil {
		return TaskResult{}, err
	}
	if len(result.Converted.HTML) > maximumConvertedHTMLBytes {
		return TaskResult{}, fmt.Errorf("%w: the converted document has %d bytes; the limit is %d", frame.ErrCapacity, len(result.Converted.HTML), maximumConvertedHTMLBytes)
	}
	for _, source := range sources[1:] {
		if source.Contract != a.contracts.Validators.Ref() {
			return TaskResult{}, fmt.Errorf("%w: the export %s of the Use must be a validator", frame.ErrContractMismatch, source)
		}
		err := framehost.BorrowExport(ctx, use, source, func(ctx context.Context, validator Validator) error {
			diagnostics, err := validator(ctx, result.Converted)
			if err == nil {
				result.Diagnostics = append(result.Diagnostics, diagnostics...)
			}
			return err
		})
		if err != nil {
			return TaskResult{}, err
		}
	}
	return result, nil
}

func (a App) Cancel(ctx context.Context, id string) error {
	if run := a.taskRun(id); run.owesSettlement() {
		return run.cancel(ctx)
	}
	return a.owner.Update(ctx, func(ctx context.Context, tx sqlite.Executor) error {
		if a.taskRun(id) != nil {
			return ErrTaskRunning
		}
		state, err := readTaskState(ctx, tx, id)
		if err != nil {
			return err
		}
		if state.terminal() {
			return nil
		}
		if state == Publishing {
			return ErrTaskOutcomeUnknown
		}
		return changedTask(tx.ExecContext(ctx, `UPDATE document_tasks SET state=? WHERE id=?`, Cancelled, id))
	})
}
