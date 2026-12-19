package document

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/Tangerg/frame/sdk/go"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	"github.com/Tangerg/frame/sdk/go/retirement"
	"github.com/Tangerg/frame/sdk/go/sqlite"
	"github.com/Tangerg/frame/sdk/go/value"
	"github.com/samber/lo"
)

type ConverterUpdateRequest struct {
	ID       string            `json:"id"`
	Revision ConverterRevision `json:"revision"`
	Path     string            `json:"path"`
}

type ConverterUpdatePhase string

const (
	ConverterApplying ConverterUpdatePhase = "applying"
	ConverterBlocked  ConverterUpdatePhase = "blocked"
	ConverterRetiring ConverterUpdatePhase = "retiring"
	ConverterChecking ConverterUpdatePhase = "checking"
	ConverterReady    ConverterUpdatePhase = "ready"
	ConverterFailed   ConverterUpdatePhase = "failed"
)

func (ConverterUpdatePhase) JSONSchemaEnum() []string {
	return []string{
		string(ConverterApplying), string(ConverterBlocked), string(ConverterRetiring),
		string(ConverterChecking), string(ConverterReady), string(ConverterFailed),
	}
}

func (phase ConverterUpdatePhase) running() bool {
	return phase == ConverterApplying || phase == ConverterRetiring || phase == ConverterChecking
}

type ConverterReadiness struct {
	Source      DocumentRef  `json:"source"`
	Title       string       `json:"title"`
	Diagnostics []Diagnostic `json:"diagnostics"`
}

type TaskSettlement struct {
	ID    string    `json:"id"`
	State TaskState `json:"state"`
}

type ConverterUpdateView struct {
	ID                string                `json:"id"`
	Revision          ConverterRevision     `json:"revision"`
	Release           value.Digest          `json:"release"`
	ObservedAt        string                `json:"observedAt"`
	Phase             ConverterUpdatePhase  `json:"phase"`
	Commit            framehost.CommitState `json:"commit,omitempty"`
	OriginalInstances []string              `json:"originalInstances,omitempty"`
	RetiredInstances  []string              `json:"retiredInstances,omitempty"`
	BlockingTasks     []TaskRetention       `json:"blockingTasks,omitempty"`
	TaskSettlements   []TaskSettlement      `json:"taskSettlements,omitempty"`
	Diagnostics       retirement.View       `json:"diagnostics"`
	Readiness         *ConverterReadiness   `json:"readiness,omitempty"`
	Failure           string                `json:"failure,omitempty"`
}

// The operation owns only ordering and the receipts it observed. The original
// Host, task owner and execution owners still decide each underlying result.
type converterUpdate struct {
	request  ConverterUpdateRequest
	expected framehost.InstallationRecord
	desired  framehost.InstallationConfig
	probe    DocumentRef

	// The worker publishes immutable progress snapshots under App.mu.
	progress converterUpdateProgress
}

type converterUpdateProgress struct {
	commit           framehost.CommitState
	originals        []string
	joined           int
	refusal          error
	blockers         []string
	blockerReadError error
	failure          error
	readiness        *ConverterReadiness
}

func (p converterUpdateProgress) phase() ConverterUpdatePhase {
	switch {
	case p.failure != nil:
		return ConverterFailed
	case p.commit == "":
		return ConverterApplying
	case p.commit == framehost.NotCommitted:
		return ConverterBlocked
	case p.joined < len(p.originals):
		return ConverterRetiring
	case p.readiness == nil:
		return ConverterChecking
	default:
		return ConverterReady
	}
}

func (a App) BeginConverterUpdate(ctx context.Context, request ConverterUpdateRequest) (ConverterUpdateView, error) {
	if !frame.ValidName(request.ID) {
		return ConverterUpdateView{}, frame.ErrInvalid
	}
	a.mu.Lock()
	current := a.update
	a.mu.Unlock()
	if current != nil && current.request.ID == request.ID {
		if current.request != request {
			return ConverterUpdateView{}, sqlite.ErrConflict
		}
		return a.ConverterUpdate(ctx, request.ID)
	}
	plugin, err := a.native.converter(request.Revision)
	if err != nil {
		return ConverterUpdateView{}, err
	}
	expected, ok := a.host.Installation(converterInstallationID)
	if !ok {
		return ConverterUpdateView{}, framehost.ErrUnavailable
	}
	probe, err := a.Reference(ctx, request.Path)
	if err != nil {
		return ConverterUpdateView{}, err
	}
	update := &converterUpdate{request: request, expected: expected, probe: probe, desired: framehost.InstallationConfig{
		ID: expected.ID, Plugin: plugin, Configuration: expected.Configuration, Enabled: expected.Enabled,
	}}
	err = a.host.Admission().Admit(ctx, func(context.Context) error {
		a.mu.Lock()
		defer a.mu.Unlock()
		if current := a.update; current != nil {
			if current.request.ID == request.ID {
				if current.request != request {
					return sqlite.ErrConflict
				}
				return nil
			}
			if current.progress.phase().running() {
				return current.inProgress()
			}
		}
		return a.startConverterUpdateLocked(update)
	})
	if err != nil {
		return ConverterUpdateView{}, err
	}
	return a.ConverterUpdate(ctx, request.ID)
}

func (a App) ContinueConverterUpdate(ctx context.Context, id string) (ConverterUpdateView, error) {
	if !frame.ValidName(id) {
		return ConverterUpdateView{}, frame.ErrInvalid
	}
	err := a.host.Admission().Admit(ctx, func(context.Context) error {
		a.mu.Lock()
		defer a.mu.Unlock()
		update := a.update
		if update == nil || update.request.ID != id {
			return sql.ErrNoRows
		}
		if update.progress.phase() == ConverterBlocked {
			return a.startConverterUpdateLocked(update)
		}
		return nil
	})
	if err != nil {
		return ConverterUpdateView{}, err
	}
	return a.ConverterUpdate(ctx, id)
}

func (a App) startConverterUpdateLocked(update *converterUpdate) error {
	work, err := a.lifetime.Enter(a.lifetime.Context())
	if err != nil {
		return err
	}
	update.progress.commit = ""
	a.update = update
	go a.applyConverterUpdate(work, update, update.progress)
	return nil
}

func (a App) applyConverterUpdate(work frame.Work, update *converterUpdate, progress converterUpdateProgress) {
	defer work.Finish()
	publish := func() {
		a.mu.Lock()
		update.progress = progress
		a.mu.Unlock()
	}
	defer func() {
		if recovered := recover(); recovered != nil {
			progress.failure = frame.CallbackPanicError("converter update", recovered)
		} else if progress.phase().running() {
			progress.failure = frame.ErrCallbackExited
		}
		publish()
	}()
	ctx := work.Context()
	var err error
	progress.originals, err = a.host.Update(ctx, update.expected, update.desired)
	progress.commit = framehost.InstallationConclusion(err)
	if err != nil {
		if progress.commit != framehost.NotCommitted || !errors.Is(err, framehost.ErrInUse) {
			progress.failure = frame.CaptureError(err)
			return
		}
		progress.refusal = err
		progress.blockerReadError = a.store.Read(ctx, func(tx sqlite.Reader) error {
			tasks, err := retainedTasks(ctx, tx, update.expected.ID)
			if err == nil {
				progress.blockers = lo.Union(progress.blockers, lo.Map(tasks, func(task TaskRetention, _ int) string { return task.ID }))
			}
			return err
		})
		return
	}
	for _, id := range progress.originals {
		publish()
		if err := a.host.WaitInstanceRetired(ctx, id); err != nil {
			progress.failure = frame.CaptureError(err)
			return
		}
		progress.joined++
	}
	publish()
	readiness, err := a.checkConverter(ctx, update)
	if err != nil {
		progress.failure = err
		return
	}
	progress.readiness = &readiness
}

func (a App) checkConverter(ctx context.Context, update *converterUpdate) (ConverterReadiness, error) {
	plan, err := a.plan(ctx)
	if err != nil {
		return ConverterReadiness{}, fmt.Errorf("plan converter readiness: %w", frame.CaptureError(err))
	}
	var result TaskResult
	err = a.host.WithUse(ctx, a.currentScope(), plan, func(use framehost.Use) error {
		expected := update.release()
		if !slices.ContainsFunc(use.Sources(), func(export framehost.ExportRef) bool {
			return export.ReleaseRef == expected && export.Contract == a.contracts.Converters.Ref()
		}) {
			return framehost.ErrStaleBinding
		}
		var err error
		result, err = a.convert(ctx, update.probe, use)
		return err
	})
	if err != nil {
		return ConverterReadiness{}, fmt.Errorf("check converter readiness: %w", frame.CaptureError(err))
	}
	// A heading can keep the entire source alive for the lifetime of this update.
	return ConverterReadiness{Source: update.probe, Title: strings.Clone(result.Converted.Title), Diagnostics: result.Diagnostics}, nil
}

func (u *converterUpdate) release() framehost.ReleaseRef {
	return framehost.ReleaseRef{InstallationID: u.desired.ID, Release: u.desired.Plugin.Revision()}
}

func (u *converterUpdate) inProgress() error {
	return fmt.Errorf("%w: observe converter update %s", framehost.ErrInUse, u.request.ID)
}

func (a App) allowNewTasks() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if update := a.update; update != nil {
		progress := update.progress
		phase := progress.phase()
		if phase.running() || phase == ConverterBlocked ||
			phase == ConverterFailed && progress.commit != framehost.NotCommitted {
			return update.inProgress()
		}
	}
	return nil
}

func (a App) ConverterUpdate(ctx context.Context, id string) (ConverterUpdateView, error) {
	if !frame.ValidName(id) {
		return ConverterUpdateView{}, frame.ErrInvalid
	}
	at := time.Now().UTC()
	a.mu.Lock()
	update := a.update
	if update == nil || update.request.ID != id {
		a.mu.Unlock()
		return ConverterUpdateView{}, sql.ErrNoRows
	}
	progress := update.progress
	a.mu.Unlock()
	originals := slices.Clone(progress.originals)
	expected := framehost.ReleaseRef{InstallationID: update.expected.ID, Release: update.expected.Release}
	view := ConverterUpdateView{
		ID: id, Revision: update.request.Revision, Release: update.release().Release, ObservedAt: at.Format(time.RFC3339Nano),
		Phase: progress.phase(), Commit: progress.commit, OriginalInstances: originals, RetiredInstances: slices.Clone(originals[:progress.joined]),
		Failure: frame.Diagnostic(progress.failure),
		Diagnostics: retirement.Observe(ctx, a.host, retirement.Subject{
			Expected: expected, OriginalInstances: originals, Refusal: errors.Join(progress.refusal, progress.failure),
		}),
	}
	if progress.readiness != nil {
		readiness := *progress.readiness
		readiness.Diagnostics = slices.Clone(readiness.Diagnostics)
		view.Readiness = &readiness
	}
	if progress.blockerReadError != nil {
		view.Diagnostics.Errors = append(view.Diagnostics.Errors, retirement.ObservationError{
			Source: taskOwnerID, Detail: frame.Diagnostic(progress.blockerReadError),
		})
	}
	if view.Phase == ConverterBlocked || len(progress.blockers) != 0 {
		err := a.store.Read(ctx, func(tx sqlite.Reader) error {
			if view.Phase == ConverterBlocked {
				tasks, err := retainedTasks(ctx, tx, expected.InstallationID)
				if err != nil {
					return err
				}
				view.BlockingTasks = tasks
			}
			for _, id := range progress.blockers {
				state, err := readTaskState(ctx, tx, id)
				if err != nil {
					return err
				}
				if state.terminal() {
					view.TaskSettlements = append(view.TaskSettlements, TaskSettlement{id, state})
				}
			}
			return nil
		})
		if err != nil {
			view.Diagnostics.Errors = append(view.Diagnostics.Errors, retirement.ObservationError{
				Source: taskOwnerID, Detail: frame.Diagnostic(err),
			})
		}
	}
	for i := range view.BlockingTasks {
		task := &view.BlockingTasks[i]
		if task.State.awaitingRunSettlement() {
			task.RunStatus, _ = a.taskRun(task.ID).observation()
		}
	}
	return view, nil
}
