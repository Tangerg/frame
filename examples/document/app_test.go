package document_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Tangerg/frame/examples/document"
	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	"github.com/Tangerg/frame/sdk/go/sqlite"
	"github.com/Tangerg/frame/sdk/go/value"
)

func application(t *testing.T) (document.App, document.Config, context.Context) {
	t.Helper()
	ctx := t.Context()
	directory := t.TempDir()
	t.Cleanup(func() {
		_ = filepath.WalkDir(directory, func(path string, entry fs.DirEntry, err error) error {
			if err == nil && entry.IsDir() {
				return os.Chmod(path, 0700)
			}
			return err
		})
	})
	documents := filepath.Join(directory, "documents")
	testcheck.NoError(t, os.Mkdir(documents, 0700))
	testcheck.NoError(t, os.WriteFile(filepath.Join(documents, "hello.md"), []byte("# Original\nHello <world>\n"), 0600))
	config := document.Config{Database: filepath.Join(directory, "workbench.db"), ContentDirectory: filepath.Join(directory, "content"), DocumentsDirectory: documents}
	app, err := document.Open(ctx, config)
	testcheck.NoError(t, err)
	t.Cleanup(func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		testcheck.Check(t, app.Close(closeCtx))
	})
	return app, config, ctx
}

func TestReferenceRequiresTheAdmittedFileReader(t *testing.T) {
	app, _, ctx := application(t)
	_, err := app.Reference(ctx, "hello.md")
	testcheck.NoError(t, err)
	testcheck.NoError(t, app.Host().Disable(ctx, "files"))
	_, err = app.Reference(ctx, "hello.md")
	testcheck.ErrorIs(t, err, framehost.ErrUnavailable, "disabled file authority still supplied a reference")
}

func TestQueueRejectsInvalidTaskIdentityBeforeSourceLookup(t *testing.T) {
	app, _, ctx := application(t)
	_, _, err := app.Queue(ctx, "", "missing.md")
	testcheck.ErrorIs(t, err, frame.ErrInvalid, "invalid task identity reached source lookup")
}

func TestHandlerKeepsTheApplicationThatIssuedIt(t *testing.T) {
	first, _, ctx := application(t)
	second, _, _ := application(t)
	if _, _, err := first.Queue(ctx, "first-task", "hello.md"); err != nil {
		t.Fatal(err)
	}
	token := strings.Repeat("a", 32)
	handler, err := first.Handler(document.HTTPConfig{ApplicationToken: token})
	testcheck.NoError(t, err)
	first = second
	_, err = first.Task(ctx, "first-task")
	testcheck.ErrorIs(t, err, sql.ErrNoRows, "replacement should have its own database")
	request := httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/tasks?id=first-task", nil)
	request.Header.Set("Authorization", "Bearer "+token)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	var task document.TaskView
	if err := json.Unmarshal(response.Body.Bytes(), &task); err != nil || response.Code != http.StatusOK || task.ID != "first-task" {
		t.Fatalf("handler lost its original task: %d %s (%v)", response.Code, response.Body.String(), err)
	}
}

func TestTaskLookupUsesTheAdmittedDefinitionID(t *testing.T) {
	app, config, ctx := application(t)
	queued, submission, err := app.Queue(ctx, "original", "hello.md")
	testcheck.NoError(t, err)
	owner, err := app.Store().Owner(submission.Owner)
	testcheck.NoError(t, err)
	err = owner.Update(ctx, func(ctx context.Context, tx sqlite.Executor) error {
		_, err := tx.ExecContext(ctx, `UPDATE document_tasks SET id='alias' WHERE id='original'`)
		return err
	})
	if err == nil {
		alias, err := app.Task(ctx, "alias")
		t.Fatalf("independently renamed task resolves to %q: %v", alias.Definition.ID, err)
	}
	testcheck.NoError(t, app.Close(ctx))
	reopened, err := document.Open(ctx, config)
	testcheck.NoError(t, err)
	defer reopened.Close(ctx)
	task, err := reopened.Task(ctx, queued.Definition.ID)
	if err != nil || task.Submission != submission || task.Definition.ID != queued.Definition.ID {
		t.Fatalf("original identity after reopening: %+v, %v", task, err)
	}
	_, err = reopened.Task(ctx, "alias")
	testcheck.ErrorIs(t, err, sql.ErrNoRows, "independent alias was persisted")
}

func TestRecoveryReadsExecutionEvidenceInsideAdmission(t *testing.T) {
	app, config, ctx := application(t)
	record, ok := app.Host().Installation("converter")
	if !ok {
		t.Fatal("missing converter")
	}
	unit := record.Unit("converter")
	attempt := framehost.Attempt{
		ID: "pending", Epoch: app.Store().Epoch(), Source: unit,
		Units:   []framehost.UnitBinding{{Source: unit, Configuration: value.Hash(nil)}},
		Profile: framehost.LocalProcess, Realm: "workbench", Scope: "workbench", ScopeGeneration: 1, Generation: 1,
	}
	_, err := app.Store().RecordAttempt(ctx, attempt)
	testcheck.NoError(t, err)
	testcheck.NoError(t, app.Close(ctx))
	reopened, err := document.Open(ctx, config)
	testcheck.NoError(t, err)
	defer reopened.Close(ctx)
	err = reopened.Host().Admission().Maintenance(ctx, func(context.Context) error {
		wait, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
		defer cancel()
		return reopened.Recover(wait)
	})
	testcheck.ErrorIs(t, err, context.DeadlineExceeded, "recovery observed execution evidence outside its admission")
	testcheck.ErrorIs(t, reopened.Recover(ctx), framehost.ErrRecoveryRequired, "unconfirmed attempt permitted recovery")
	testcheck.NoError(t, reopened.Store().ReleaseAttempt(ctx, attempt.LocalExit("not-started", "original launch never began")))
	testcheck.NoError(t, reopened.Recover(ctx))
	if _, _, err := reopened.Queue(ctx, "recovered", "hello.md"); err != nil {
		t.Fatalf("confirmed recovery did not reopen task admission: %v", err)
	}
}

func TestQueuedBusinessBindingBlocksReplaceAndOriginalResultIsStable(t *testing.T) {
	app, config, ctx := application(t)
	reference, err := app.Reference(ctx, "hello.md")
	testcheck.NoError(t, err)
	prepared, err := app.PrepareTask(ctx, "task-one", reference)
	testcheck.NoError(t, err)
	settlement, err := app.CommitTask(ctx, prepared)
	if err != nil || settlement.State != framehost.Committed || settlement.ID != prepared.Submission() {
		t.Fatalf("admission: %+v %v", settlement, err)
	}
	if _, err := app.CommitTask(ctx, prepared); err != nil {
		t.Fatalf("lost submission ACK executed another insert: %v", err)
	}
	installed, ok := app.Host().Installation("converter")
	if !ok {
		t.Fatal("converter installation missing")
	}
	unchanged := beginUpdate(t, ctx, app, "unchanged-converter", "1", document.ConverterReady)
	if len(unchanged.OriginalInstances) != 0 || unchanged.Release != installed.Release {
		t.Fatalf("the current revision did not reuse its original definition: %+v", unchanged)
	}
	want := framehost.RetainedDependency{
		OwnerID:    settlement.ID.Owner,
		Dependency: framehost.ReleaseRef{InstallationID: installed.ID, Release: installed.Release},
	}
	token := strings.Repeat("a", 32)
	handler, err := app.Handler(document.HTTPConfig{ApplicationToken: token})
	testcheck.NoError(t, err)
	const updateID = "original-update"
	request := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/converter/updates", strings.NewReader(`{"id":"original-update","revision":"2","path":"hello.md"}`))
	request.Header.Set("Authorization", "Bearer "+token)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	var started document.ConverterUpdateView
	if err := json.Unmarshal(response.Body.Bytes(), &started); err != nil || response.Code != http.StatusOK || started.ID != updateID {
		t.Fatalf("converter HTTP response lost the operation: %d %s (%v)", response.Code, response.Body, err)
	}
	refused := waitConverterUpdate(t, ctx, app, updateID, document.ConverterBlocked)
	if refused.Commit != framehost.NotCommitted || refused.Diagnostics.RetainedConflict == nil ||
		*refused.Diagnostics.RetainedConflict != want || len(refused.OriginalInstances) != 0 ||
		len(refused.BlockingTasks) != 1 || refused.BlockingTasks[0].ID != "task-one" {
		t.Fatalf("waiting task did not expose its original converter retention: %+v", refused)
	}
	task, err := app.Run(ctx, "task-one")
	if err != nil || task.State != document.Completed || task.Result == nil {
		t.Fatalf("run: %+v %v", task, err)
	}
	if task.Result.Converted.Title != "Original" || !strings.Contains(task.Result.Converted.HTML, "Hello &lt;world&gt;") {
		t.Fatalf("typed native file import/converter chain: %+v", task.Result)
	}
	_, err = app.ContinueConverterUpdate(ctx, updateID)
	testcheck.NoError(t, err)
	ready := waitConverterUpdate(t, ctx, app, updateID, document.ConverterReady)
	if len(ready.OriginalInstances) != 1 || !slices.Equal(ready.RetiredInstances, ready.OriginalInstances) ||
		ready.Readiness == nil || ready.Readiness.Title != "Original" || ready.Diagnostics.RetainedConflict == nil ||
		*ready.Diagnostics.RetainedConflict != want {
		t.Fatalf("the original update lost its readiness or earlier refusal: %+v", ready)
	}
	testcheck.NoError(t, os.WriteFile(filepath.Join(config.DocumentsDirectory, "hello.md"), []byte("# Changed"), 0600))
	again, err := app.Run(ctx, "task-one")
	if err != nil || again.Result.Converted.Title != "Original" {
		t.Fatalf("original task was replayed: %+v %v", again, err)
	}
	current, ok := app.Host().Installation("converter")
	if !ok || current.Release == installed.Release {
		t.Fatalf("converter update kept the old record: %+v", current)
	}
	const nextTaskID = "task-two"
	fresh, _, err := app.Queue(ctx, nextTaskID, "hello.md")
	testcheck.NoError(t, err)
	if !slices.ContainsFunc(fresh.Definition.Binding.Roots, func(ref framehost.ExportRef) bool {
		return ref.ReleaseRef == (framehost.ReleaseRef{InstallationID: current.ID, Release: current.Release})
	}) {
		t.Fatalf("new task captured another converter: %+v", fresh.Definition.Binding.Roots)
	}
	fresh, err = app.Run(ctx, nextTaskID)
	if err != nil || fresh.Result == nil || fresh.Result.Converted.Title != "Changed" {
		t.Fatalf("new converter did not run the actual document task: %+v %v", fresh, err)
	}
	observed, err := app.ObserveSubmission(ctx, prepared)
	if err != nil || observed.State != framehost.Committed {
		t.Fatalf("admission history changed with current references: %+v %v", observed, err)
	}
	theme, err := app.Theme(ctx)
	if err != nil || !strings.Contains(theme, "color-scheme") {
		t.Fatalf("static-resource driver: %q %v", theme, err)
	}
}

func TestPreparedCaptureIsRejectedAfterConcurrentDisable(t *testing.T) {
	app, _, ctx := application(t)
	reference, err := app.Reference(ctx, "hello.md")
	testcheck.NoError(t, err)
	prepared, err := app.PrepareTask(ctx, "stale", reference)
	testcheck.NoError(t, err)
	testcheck.NoError(t, app.Host().Disable(ctx, "converter"))
	settlement, err := app.CommitTask(ctx, prepared)
	if !errors.Is(err, framehost.ErrStaleBinding) || settlement.State != framehost.NotCommitted {
		t.Fatalf("stale capture committed: %+v %v", settlement, err)
	}
	_, err = app.Task(ctx, "stale")
	testcheck.ErrorIs(t, err, sql.ErrNoRows, "rejected admission wrote business state")
}

func TestQueuedTaskRestoresExactGraphAndRejectsChangedSource(t *testing.T) {
	app, config, ctx := application(t)
	original, receipt, err := app.Queue(ctx, "retained", "hello.md")
	testcheck.NoError(t, err)
	testcheck.NoError(t, app.Close(ctx))
	restored, err := document.Open(ctx, config)
	testcheck.NoError(t, err)
	t.Cleanup(func() { testcheck.Check(t, restored.Close(context.Background())) })
	again, repeated, err := restored.Queue(ctx, "retained", "hello.md")
	if err != nil || receipt != repeated {
		t.Fatalf("idempotent domain request: %+v %v", repeated, err)
	}
	before, _ := original.Definition.Binding.Identity()
	after, _ := again.Definition.Binding.Identity()
	if before != after {
		t.Fatal("restoration selected a new graph")
	}
	blocked := beginUpdate(t, ctx, restored, "restored-update", "2", document.ConverterBlocked)
	if len(blocked.BlockingTasks) != 1 || blocked.BlockingTasks[0].ID != "retained" {
		t.Fatalf("restored task did not retain exact dependency: %+v", blocked)
	}
	testcheck.NoError(t, os.WriteFile(filepath.Join(config.DocumentsDirectory, "hello.md"), []byte("# New revision"), 0600))
	failed, err := restored.Run(ctx, "retained")
	if !errors.Is(err, document.ErrSourceChanged) || failed.State != document.Failed {
		t.Fatalf("changed source was consumed: %+v %v", failed, err)
	}
	_, err = restored.ContinueConverterUpdate(ctx, blocked.ID)
	testcheck.NoError(t, err)
	update := waitConverterUpdate(t, ctx, restored, blocked.ID, document.ConverterFailed)
	if update.Commit != framehost.Committed || update.Readiness != nil || !strings.Contains(update.Failure, document.ErrSourceChanged.Error()) {
		t.Fatalf("the readiness failure lost the actual commit: %+v", update)
	}
	beginUpdate(t, ctx, restored, "fresh-readiness-check", "2", document.ConverterReady)
}

func TestBootstrapResumesEachCommittedPrefix(t *testing.T) {
	for installed := 0; installed <= 4; installed++ {
		t.Run(fmt.Sprint(installed), func(t *testing.T) {
			first, config, ctx := application(t)
			testcheck.NoError(t, first.Close(ctx))
			db, err := sql.Open("sqlite", config.Database)
			testcheck.NoError(t, err)
			_, err = db.Exec(`DELETE FROM document_bootstrap`)
			testcheck.NoError(t, err)
			for _, missing := range []string{"files", "converter", "validators", "preview"}[installed:] {
				_, err = db.Exec(`DELETE FROM frame_installations WHERE id=?`, missing)
				testcheck.NoError(t, err)
			}
			testcheck.NoError(t, db.Close())
			restored, err := document.Open(ctx, config)
			testcheck.NoError(t, err)
			defer restored.Close(ctx)
			records, err := restored.Store().Installations(ctx)
			if err != nil || len(records) != 4 {
				t.Fatal(records, err)
			}
		})
	}
}

func TestCompletedBootstrapHonorsLaterUninstall(t *testing.T) {
	first, config, ctx := application(t)
	testcheck.NoError(t, first.Host().Uninstall(ctx, "preview"))
	testcheck.NoError(t, first.Close(ctx))
	restored, err := document.Open(ctx, config)
	testcheck.NoError(t, err)
	defer restored.Close(ctx)
	if _, present := restored.Host().Installation("preview"); present {
		t.Fatal("uninstalled default resurrected")
	}
}

func TestTaskFinishesWithNoReceiptCapacity(t *testing.T) {
	a, cfg, ctx := application(t)
	testcheck.NoError(t, a.Close(ctx))
	cfg.MaxSubmissionsPerOwner = 2
	var err error
	a, err = document.Open(ctx, cfg)
	testcheck.NoError(t, err)
	defer a.Close(ctx)
	if _, _, err = a.Queue(ctx, "first", "hello.md"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := a.Queue(ctx, "waiting", "hello.md"); err != nil {
		t.Fatal(err)
	}
	result, err := a.Run(ctx, "first")
	if err != nil || result.State != document.Completed {
		t.Fatal(result, err)
	}
	if _, _, err = a.Queue(ctx, "second", "hello.md"); err != nil {
		t.Fatal(err)
	}
	testcheck.NoError(t, a.Cancel(ctx, "second"))
}

func TestFailedQueueKeepsEarlierSubmissionEvidence(t *testing.T) {
	initial, config, ctx := application(t)
	testcheck.NoError(t, initial.Close(ctx))
	config.MaxSubmissionsPerOwner = 1
	app, err := document.Open(ctx, config)
	testcheck.NoError(t, err)
	defer app.Close(ctx)
	source, err := app.Reference(ctx, "hello.md")
	testcheck.NoError(t, err)
	original, err := app.PrepareTask(ctx, "original", source)
	testcheck.NoError(t, err)
	_, err = app.CommitTask(ctx, original)
	testcheck.NoError(t, err)
	db, err := sql.Open("sqlite", config.Database)
	testcheck.NoError(t, err)
	defer db.Close()
	if _, err := db.ExecContext(ctx, `CREATE TRIGGER refuse_reservation BEFORE INSERT ON frame_submissions BEGIN SELECT RAISE(ABORT,'reservation unavailable'); END`); err != nil {
		t.Fatal(err)
	}
	if _, _, err := app.Queue(ctx, "next", "hello.md"); err == nil || !strings.Contains(err.Error(), "reservation unavailable") {
		t.Fatalf("expected the new reservation to fail: %v", err)
	}
	if receipt, err := app.ObserveSubmission(ctx, original); err != nil || receipt.State != framehost.Committed || string(receipt.Evidence) != "original" {
		t.Fatalf("failed reservation consumed earlier task evidence: %+v, %v", receipt, err)
	}
	_, err = db.ExecContext(ctx, `DROP TRIGGER refuse_reservation`)
	testcheck.NoError(t, err)
	owner, err := app.Store().Owner(original.Submission().Owner)
	testcheck.NoError(t, err)
	testcheck.NoError(t, owner.RetainEvidence(ctx, original.Submission(), "reader"))
	_, _, err = app.Queue(ctx, "next", "hello.md")
	testcheck.ErrorIs(t, err, frame.ErrCapacity, "a new reservation displaced a pinned receipt")
	testcheck.NoError(t, owner.ReleaseEvidence(ctx, original.Submission(), "reader"))
	if _, next, err := app.Queue(ctx, "next", "hello.md"); err != nil || next.Sequence != original.Submission().Sequence+1 {
		t.Fatalf("retry did not reserve the next sequence: %+v, %v", next, err)
	}
}

func TestExplicitHeadingCanMatchDocumentName(t *testing.T) {
	a, cfg, ctx := application(t)
	testcheck.NoError(t, os.WriteFile(filepath.Join(cfg.DocumentsDirectory, "hello.md"), []byte("# hello.md"), 0600))
	if _, _, err := a.Queue(ctx, "title", "hello.md"); err != nil {
		t.Fatal(err)
	}
	task, err := a.Run(ctx, "title")
	if err != nil || task.Result == nil || len(task.Result.Diagnostics) != 0 {
		t.Fatal(task, err)
	}
}

func TestHTTPDistinguishesCredentialsAndMissingTasks(t *testing.T) {
	a, _, _ := application(t)
	token := strings.Repeat("a", 32)
	h, err := a.Handler(document.HTTPConfig{ApplicationToken: token})
	testcheck.NoError(t, err)
	for _, tc := range []struct {
		auth   string
		status int
		code   string
	}{{token, 401, "unauthenticated"}, {"Bearer " + token, 404, "not_found"}} {
		req := httptest.NewRequest(http.MethodGet, "/api/tasks?id=missing", nil)
		req.Header.Set("Authorization", tc.auth)
		response := httptest.NewRecorder()
		h.ServeHTTP(response, req)
		var body struct {
			Code string
			Task json.RawMessage
		}
		if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil || body.Code != tc.code || len(body.Task) != 0 || response.Code != tc.status {
			t.Fatal(response.Body, err)
		}
	}
}

func TestHTTPQueryPreservesOriginalTaskIdentity(t *testing.T) {
	app, _, ctx := application(t)
	token := strings.Repeat("q", 32)
	handler, err := app.Handler(document.HTTPConfig{ApplicationToken: token})
	testcheck.NoError(t, err)
	for _, id := range []string{".", "..", "slash?/%", "文档", "a+b&x=y#fragment"} {
		t.Run(id, func(t *testing.T) {
			if _, _, err := app.Queue(ctx, id, "hello.md"); err != nil {
				t.Fatal(err)
			}
			query := url.Values{"id": {id}}
			request := httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/tasks?"+query.Encode(), nil)
			request.Header.Set("Authorization", "Bearer "+token)
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			var task document.TaskView
			if err := json.Unmarshal(response.Body.Bytes(), &task); err != nil || response.Code != http.StatusOK || task.ID != id {
				t.Fatalf("original task lookup: status %d, task %+v, error %v", response.Code, task, err)
			}
			testcheck.NoError(t, app.Cancel(ctx, id))
		})
	}
}

func TestHTTPQueryRejectsUnboundOrAmbiguousInputs(t *testing.T) {
	app, _, ctx := application(t)
	token := strings.Repeat("q", 32)
	handler, err := app.Handler(document.HTTPConfig{ApplicationToken: token})
	testcheck.NoError(t, err)
	for _, path := range []string{
		"/api/tasks", "/api/tasks?id=first&id=second", "/api/tasks?id=first&other=value",
		"/api/tasks?id=%", "/api/theme?unexpected=value", "/api/contracts?unexpected=value",
	} {
		t.Run(path, func(t *testing.T) {
			request := httptest.NewRequestWithContext(ctx, http.MethodGet, path, nil)
			request.Header.Set("Authorization", "Bearer "+token)
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if response.Code != http.StatusBadRequest {
				t.Fatalf("invalid query status %d: %s", response.Code, response.Body)
			}
		})
	}
}
