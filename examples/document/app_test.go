package document_test

import (
	"bytes"
	"context"
	"database/sql"
	jsonv1 "encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"mime"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/iotest"
	"time"

	"github.com/Tangerg/frame/examples/document"
	"github.com/Tangerg/frame/internal/testcheck"
	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/runtime/sqlite"
	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

func application(t *testing.T) (document.App, document.Config, context.Context) {
	t.Helper()
	ctx := t.Context()
	directory := t.TempDir()
	t.Cleanup(func() {
		_ = filepath.WalkDir(directory, func(path string, entry fs.DirEntry, err error) error {
			if err == nil && entry.IsDir() {
				return os.Chmod(path, 0o700)
			}
			return err
		})
	})
	documents := filepath.Join(directory, "documents")
	testcheck.NoError(t, os.Mkdir(documents, 0o700))
	testcheck.NoError(t, os.WriteFile(filepath.Join(documents, "hello.md"), []byte("# Original\nHello <world>\n"), 0o600))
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
	testcheck.NoError(t, app.Host().Disable(ctx, "files", nil))
	_, err = app.Reference(ctx, "hello.md")
	testcheck.ErrorIs(t, err, framehost.ErrUnavailable, "disabled file authority still supplied a reference")
}

func TestQueueRejectsInvalidTaskIdentityBeforeSourceLookup(t *testing.T) {
	app, _, ctx := application(t)
	_, _, err := app.Queue(ctx, "", "missing.md")
	testcheck.ErrorIs(t, err, frame.ErrInvalid, "invalid task identity reached source lookup")
}

func TestTaskStorageBindsIdentityAndOutcomeToTheOriginalRun(t *testing.T) {
	app, config, ctx := application(t)
	queued, submission, err := app.Queue(ctx, "original", "hello.md")
	testcheck.NoError(t, err)
	owner, err := app.Store().Owner(submission.Owner)
	testcheck.NoError(t, err)
	orphan := queued.Definition
	orphan.ID = "alias"
	encoded, err := jsonv1.Marshal(orphan)
	testcheck.NoError(t, err)
	err = owner.Update(ctx, func(ctx context.Context, tx sqlite.Executor) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO document_tasks(definition,state) VALUES(?,?)`, encoded, document.Queued)
		return err
	})
	testcheck.Error(t, err, "task minted its own submission sequence")
	for _, change := range []string{
		`id='alias'`,
		`run_epoch=1`,
		`state='unsettled'`,
		`state='completed',run_epoch=1`,
		`state='completed',run_epoch=1,result=CAST('null' AS BLOB)`,
		`state='publishing',run_epoch=1,result=CAST('{"converted":{}}' AS BLOB)`,
		`state='failed',run_epoch=1,result=CAST('{"converted":{}}' AS BLOB)`,
		`state='cancelled',failure='stale failure'`,
	} {
		err = owner.Update(ctx, func(ctx context.Context, tx sqlite.Executor) error {
			_, err := tx.ExecContext(ctx, `UPDATE document_tasks SET `+change+` WHERE id='original'`)
			return err
		})
		if err == nil {
			t.Fatalf("stored contradictory task: %s", change)
		}
	}
	testcheck.NoError(t, app.Close(ctx))
	reopened, err := document.Open(ctx, config)
	testcheck.NoError(t, err)
	defer reopened.Close(ctx)
	task, err := reopened.Task(ctx, queued.Definition.ID)
	if err != nil || task.Submission != submission || task.Definition.ID != queued.Definition.ID || task.State != document.Queued {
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
		Units:   []framehost.UnitBinding{{Source: unit, Configuration: framevalue.Hash(nil)}},
		Profile: frame.LocalProcess, Realm: "workbench", Scope: "workbench", ScopeGeneration: 1, Generation: 1,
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
	testcheck.NoError(t, reopened.Store().SettleAttempt(ctx, attempt, attempt.LocalExit("not-started", "original launch never began")))
	testcheck.NoError(t, reopened.Recover(ctx))
	_, _, err = reopened.Queue(ctx, "recovered", "hello.md")
	testcheck.ErrorIs(t, err, nil, "confirmed recovery did not reopen task admission")
}

func TestForgottenPagesLetTheNextStartAcceptTasks(t *testing.T) {
	app, config, ctx := application(t)
	preview, installed := app.Host().Installation("preview")
	if !installed {
		t.Fatal("the preview was not installed")
	}
	unit := preview.Unit("preview")
	openPage := func(app document.App, realm framehost.RealmID) {
		t.Helper()
		_, err := app.Store().RegisterRealm(ctx, sqlite.RealmCredential{ID: realm, OperationID: string(realm), ResumeVerifier: framevalue.Hash(nil)})
		testcheck.NoError(t, err)
		_, err = app.Store().RecordAttempt(ctx, framehost.Attempt{
			ID: "preview-" + string(realm), Epoch: app.Store().Epoch(), Source: unit,
			Units:   []framehost.UnitBinding{{Source: unit, Configuration: framevalue.Hash(nil)}},
			Profile: frame.BrowserJS, Realm: string(realm), Scope: "workbench", ScopeGeneration: 1, Generation: 1,
		})
		testcheck.NoError(t, err)
	}
	openPage(app, "closed")
	openPage(app, "open")
	testcheck.NoError(t, app.Close(ctx))
	reopened, err := document.Open(ctx, config)
	testcheck.NoError(t, err)
	defer reopened.Close(ctx)
	released := func(id string) bool {
		t.Helper()
		record, err := reopened.Store().Attempt(ctx, id)
		testcheck.NoError(t, err)
		return record.ExitProven()
	}

	token := strings.Repeat("a", 32)
	handler, err := reopened.Handler(document.HTTPConfig{ApplicationToken: token})
	testcheck.NoError(t, err)
	request := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/queue", strings.NewReader(`{"id":"first","path":"hello.md"}`))
	request.Header.Set("Authorization", "Bearer "+token)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	var failure document.APIFailure
	testcheck.NoError(t, jsonv1.Unmarshal(response.Body.Bytes(), &failure))
	testcheck.Equal(t, failure.Code, document.FailurePreviewUnreleased, "task while pages of an earlier start still owe their release")

	testcheck.ErrorIs(t, reopened.ForgetPages(ctx, "open"), framehost.ErrRecoveryRequired, "the open page was forgotten as well")
	if !released("preview-closed") || released("preview-open") {
		t.Fatal("only the preview of the closed page must be settled")
	}
	testcheck.NoError(t, reopened.ForgetPages(ctx, ""))
	_, _, err = reopened.Queue(ctx, "first", "hello.md")
	testcheck.NoError(t, err)
	openPage(reopened, "later")
	testcheck.ErrorIs(t, reopened.Recover(ctx), nil, "a page of this start does not stop the tasks")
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
	_, err = app.CommitTask(ctx, prepared)
	testcheck.ErrorIs(t, err, nil, "lost submission ACK executed another insert")
	installed, ok := app.Host().Installation("converter")
	if !ok {
		t.Fatal("converter installation missing")
	}
	unchanged := beginUpdate(ctx, t, app, "unchanged-converter", "1", document.ConverterReady)
	if len(unchanged.OriginalInstances) != 0 || unchanged.Release != installed.Release {
		t.Fatalf("the current revision did not reuse its original definition: %+v", unchanged)
	}
	want := framehost.RetainedDependency{
		OwnerID:    settlement.ID.Owner,
		Dependency: frame.ReleaseRef{InstallationID: installed.ID, Release: installed.Release},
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
	if err := jsonv1.Unmarshal(response.Body.Bytes(), &started); err != nil || response.Code != http.StatusOK || started.ID != updateID {
		t.Fatalf("converter HTTP response lost the operation: %d %s (%v)", response.Code, response.Body, err)
	}
	refused := waitConverterUpdate(ctx, t, app, updateID, document.ConverterBlocked)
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
	ready := waitConverterUpdate(ctx, t, app, updateID, document.ConverterReady)
	if len(ready.OriginalInstances) != 1 || !slices.Equal(ready.RetiredInstances, ready.OriginalInstances) ||
		ready.Readiness == nil || ready.Readiness.Title != "Original" || ready.Diagnostics.RetainedConflict == nil ||
		*ready.Diagnostics.RetainedConflict != want {
		t.Fatalf("the original update lost its readiness or earlier refusal: %+v", ready)
	}
	testcheck.NoError(t, os.WriteFile(filepath.Join(config.DocumentsDirectory, "hello.md"), []byte("# Changed"), 0o600))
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
	if !slices.ContainsFunc(fresh.Definition.Binding.Roots, func(ref frame.ExportRef) bool {
		return ref.ReleaseRef == (frame.ReleaseRef{InstallationID: current.ID, Release: current.Release})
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
	testcheck.NoError(t, app.Host().Disable(ctx, "converter", nil))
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
	_, _, err = restored.Queue(ctx, "retained", "other.md")
	testcheck.ErrorIs(t, err, document.ErrIDTaken, "one ID named two documents")
	before, _ := original.Definition.Binding.Identity()
	after, _ := again.Definition.Binding.Identity()
	testcheck.Equal(t, before, after, "restoration selected a new graph")
	blocked := beginUpdate(ctx, t, restored, "restored-update", "2", document.ConverterBlocked)
	if len(blocked.BlockingTasks) != 1 || blocked.BlockingTasks[0].ID != "retained" {
		t.Fatalf("restored task did not retain exact dependency: %+v", blocked)
	}
	testcheck.NoError(t, os.WriteFile(filepath.Join(config.DocumentsDirectory, "hello.md"), []byte("# New revision"), 0o600))
	failed, err := restored.Run(ctx, "retained")
	if !errors.Is(err, document.ErrSourceChanged) || failed.State != document.Failed {
		t.Fatalf("changed source was consumed: %+v %v", failed, err)
	}
	_, err = restored.ContinueConverterUpdate(ctx, blocked.ID)
	testcheck.NoError(t, err)
	update := waitConverterUpdate(ctx, t, restored, blocked.ID, document.ConverterFailed)
	if update.Commit != framehost.Committed || update.Readiness != nil || !strings.Contains(update.Failure, document.ErrSourceChanged.Error()) {
		t.Fatalf("the readiness failure lost the actual commit: %+v", update)
	}
	beginUpdate(ctx, t, restored, "fresh-readiness-check", "2", document.ConverterReady)
}

func TestBootstrapResumesEachCommittedPrefix(t *testing.T) {
	for _, installed := range []int{0, 2, 4} {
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
	testcheck.NoError(t, first.Host().Uninstall(ctx, "preview", nil))
	testcheck.NoError(t, first.Close(ctx))
	restored, err := document.Open(ctx, config)
	testcheck.NoError(t, err)
	defer restored.Close(ctx)
	if _, present := restored.Host().Installation("preview"); present {
		t.Fatal("uninstalled default resurrected")
	}
}

func TestPreviewArtifactFollowsTheInstalledRelease(t *testing.T) {
	app, _, ctx := application(t)
	host := app.Host()
	preview, found := host.Installation("preview")
	if !found {
		t.Fatal("the preview was not installed")
	}
	handler, err := app.Handler(document.HTTPConfig{ApplicationToken: strings.Repeat("a", 32)})
	testcheck.NoError(t, err)
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	release := server.URL + "/frame/artifacts/" + preview.Release.String()
	status := func(name string, want int) {
		t.Helper()
		response, err := server.Client().Get(release + name)
		testcheck.NoError(t, err)
		defer response.Body.Close()
		testcheck.Equal(t, response.StatusCode, want, name)
	}
	status("/preview.js", http.StatusOK)
	status("/unknown.js", http.StatusNotFound)
	testcheck.NoError(t, host.Disable(ctx, preview.ID, nil))
	status("/preview.js", http.StatusNotFound)
	testcheck.NoError(t, host.Enable(ctx, preview.ID, nil))
	status("/preview.js", http.StatusOK)
	testcheck.NoError(t, host.Uninstall(ctx, preview.ID, nil))
	status("/preview.js", http.StatusNotFound)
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
	_, _, err = a.Queue(ctx, "waiting", "hello.md")
	testcheck.NoError(t, err)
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
	_, err = db.ExecContext(ctx, `CREATE TRIGGER refuse_reservation BEFORE INSERT ON frame_submissions BEGIN SELECT RAISE(ABORT,'reservation unavailable'); END`)
	testcheck.NoError(t, err)
	if _, _, err := app.Queue(ctx, "next", "hello.md"); err == nil || !strings.Contains(err.Error(), "reservation unavailable") {
		t.Fatalf("Queue() = %v, want the refusal of the trigger", err)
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
	testcheck.NoError(t, os.WriteFile(filepath.Join(cfg.DocumentsDirectory, "hello.md"), []byte("# hello.md"), 0o600))
	_, _, err := a.Queue(ctx, "title", "hello.md")
	testcheck.NoError(t, err)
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
			Task jsonv1.RawMessage
		}
		if err := jsonv1.Unmarshal(response.Body.Bytes(), &body); err != nil || body.Code != tc.code || len(body.Task) != 0 || response.Code != tc.status {
			t.Fatal(response.Body, err)
		}
	}
}

func TestHTTPLogsOnlyTheCausesThatItsAnswerHides(t *testing.T) {
	app, config, ctx := application(t)
	testcheck.NoError(t, app.Close(ctx))
	var log bytes.Buffer
	config.Log = slog.New(slog.NewTextHandler(&log, nil))
	app, err := document.Open(ctx, config)
	testcheck.NoError(t, err)
	token := strings.Repeat("a", 32)
	handler, err := app.Handler(document.HTTPConfig{ApplicationToken: token})
	testcheck.NoError(t, err)
	queue := func() io.Reader { return strings.NewReader(`{"id":"first","path":"hello.md"}`) }
	expect := func(ctx context.Context, body io.Reader, code document.FailureCode, cause string) {
		t.Helper()
		log.Reset()
		request := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/queue", body)
		request.Header.Set("Authorization", "Bearer "+token)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		var failure document.APIFailure
		testcheck.NoError(t, jsonv1.Unmarshal(response.Body.Bytes(), &failure))
		testcheck.Equal(t, failure.Code, code, "failure code")
		entry := log.String()
		if (entry == "") != (cause == "") || !strings.Contains(entry, cause) {
			t.Errorf("%s: log %q, want the cause %q", code, entry, cause)
		}
		if cause != "" && (!strings.Contains(entry, "/api/queue") || strings.Contains(failure.Message, cause)) {
			t.Errorf("%s: the request and the cause belong in the log: log %q, answer %q", code, entry, failure.Message)
		}
	}
	left, leave := context.WithCancel(ctx)
	leave()
	expect(left, queue(), document.FailureRequestEnded, "")
	expect(ctx, iotest.ErrReader(io.ErrUnexpectedEOF), document.FailureInvalidRequest, "")
	const lost = "the disk is full"
	app.Host().Admission().RequireRecovery(errors.New(lost))
	expect(ctx, queue(), document.FailureRestartRequired, lost)
	testcheck.NoError(t, app.Host().Admission().Recover(ctx, func(context.Context) error { return nil }))
	testcheck.NoError(t, app.Close(ctx))
	expect(ctx, queue(), document.FailureInternal, frame.ErrClosed.Error())
}

func TestHTTPQueryPreservesOriginalTaskIdentity(t *testing.T) {
	app, _, ctx := application(t)
	token := strings.Repeat("q", 32)
	handler, err := app.Handler(document.HTTPConfig{ApplicationToken: token})
	testcheck.NoError(t, err)
	for _, id := range []string{".", "..", "slash?/%", "文档", "a+b&x=y#fragment"} {
		t.Run(id, func(t *testing.T) {
			_, _, err := app.Queue(ctx, id, "hello.md")
			testcheck.NoError(t, err)
			query := url.Values{"id": {id}}
			request := httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/tasks?"+query.Encode(), nil)
			request.Header.Set("Authorization", "Bearer "+token)
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			var task document.TaskView
			if err := jsonv1.Unmarshal(response.Body.Bytes(), &task); err != nil || response.Code != http.StatusOK || task.ID != id {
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

type lostPublicationReply struct {
	*document.PublicationStore
	calls        int
	observeReply func(document.PublicationReceipt) document.PublicationReceipt
}

type queuePublisher struct {
	*document.PublicationStore
	capturing func()
}

func (p *queuePublisher) Identity() framevalue.Digest {
	if p.capturing != nil {
		p.capturing()
	}
	return p.PublicationStore.Identity()
}

func TestConcurrentQueueReservesOneOriginalSubmission(t *testing.T) {
	initial, config, ctx := application(t)
	testcheck.NoError(t, initial.Close(ctx))
	store, err := document.OpenPublicationStore(t.TempDir())
	testcheck.NoError(t, err)
	defer store.Close()
	publisher := &queuePublisher{PublicationStore: store}
	config.Publisher = publisher
	app, err := document.Open(ctx, config)
	testcheck.NoError(t, err)
	defer app.Close(context.Background())
	capturing, advance := make(chan struct{}, 2), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(advance) })
	defer unblock()
	publisher.capturing = func() {
		capturing <- struct{}{}
		<-advance
	}
	type queued struct {
		task document.Task
		err  error
	}
	requests := make(chan queued, 2)
	for range cap(requests) {
		go func() {
			task, _, err := app.Queue(ctx, "same-task", "hello.md")
			requests <- queued{task, err}
		}()
	}
	for range cap(requests) {
		select {
		case <-capturing:
		case early := <-requests:
			t.Fatalf("queue returned before both captures existed: %v", early.err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	unblock()
	first, second := <-requests, <-requests
	if first.err != nil || second.err != nil || first.task.Submission != second.task.Submission ||
		first.task.Definition.Publication == nil || second.task.Definition.Publication == nil ||
		*first.task.Definition.Publication != *second.task.Definition.Publication {
		t.Fatalf("competing requests did not keep the original task: %+v, %+v", first, second)
	}
	publisher.capturing = nil
	_, next, err := app.Queue(ctx, "next-task", "hello.md")
	if err != nil || next.Sequence != first.task.Submission.Sequence+1 {
		t.Fatalf("duplicate queue consumed a second reservation: first %+v, next %+v, error %v", first.task.Submission, next, err)
	}
}

func TestPublicationRunsTheHostOrderedValidatorBindings(t *testing.T) {
	initial, config, ctx := application(t)
	testcheck.NoError(t, initial.Close(ctx))
	publisher, err := document.OpenPublicationStore(t.TempDir())
	testcheck.NoError(t, err)
	defer publisher.Close()
	config.Publisher = publisher
	app, err := document.Open(ctx, config)
	testcheck.NoError(t, err)
	defer app.Close(context.Background())
	const first, last = "review-first", "review-last"
	var called []string
	for _, metadata := range []document.ValidatorMetadata{{Name: last, Order: 30}, {Name: first, Order: 20}} {
		installDocumentValidator(t, app, metadata, func(context.Context, document.Converted) ([]document.Diagnostic, error) {
			called = append(called, metadata.Name)
			return nil, nil
		})
	}
	publish := func(id string) {
		t.Helper()
		_, _, err := app.Queue(ctx, id, "hello.md")
		testcheck.NoError(t, err)
		task, err := app.Run(ctx, id)
		if err != nil || task.State != document.Completed || task.Result == nil || task.Result.Publication == nil {
			t.Fatalf("ordered task did not publish: %+v, %v", task, err)
		}
	}
	publish("with-both-validators")
	if !slices.Equal(called, []string{first, last}) {
		t.Fatalf("installation order replaced host validator order: %v", called)
	}
	testcheck.NoError(t, app.Host().Uninstall(ctx, first, nil))
	testcheck.NoError(t, app.Host().WaitRetired(ctx, first))
	called = nil
	publish("after-early-validator-retired")
	if !slices.Equal(called, []string{last}) {
		t.Fatalf("next task used a retired validator: %v", called)
	}
	called = nil
	testcheck.NoError(t, os.WriteFile(filepath.Join(config.DocumentsDirectory, "large.md"), bytes.Repeat([]byte("&"), 2<<20), 0o600))
	_, _, err = app.Queue(ctx, "too-large", "large.md")
	testcheck.NoError(t, err)
	task, err := app.Run(ctx, "too-large")
	if !errors.Is(err, frame.ErrCapacity) || task.State != document.Failed || task.Result != nil || len(called) != 0 {
		t.Fatalf("oversized conversion reached validation or publication: %v, %v, %v", called, task.State, err)
	}
}

func (p *lostPublicationReply) Publish(ctx context.Context, command framevalue.Digest, content io.Reader) (document.PublicationReceipt, error) {
	p.calls++
	receipt, err := p.PublicationStore.Publish(ctx, command, content)
	return receipt, errors.Join(io.ErrUnexpectedEOF, err)
}

func (p *lostPublicationReply) Receipt(ctx context.Context, command framevalue.Digest) (document.PublicationReceipt, error) {
	receipt, err := p.PublicationStore.Receipt(ctx, command)
	if err == nil && p.observeReply != nil {
		receipt = p.observeReply(receipt)
	}
	return receipt, err
}

func TestPublishedArtifactSurvivesAReplyLossAndHostReopen(t *testing.T) {
	initial, config, ctx := application(t)
	testcheck.NoError(t, initial.Close(ctx))
	const controlFrameBytes = 1 << 20
	source := "# Published\n" + strings.Repeat("a", controlFrameBytes)
	testcheck.NoError(t, os.WriteFile(filepath.Join(config.DocumentsDirectory, "hello.md"), []byte(source), 0o600))
	directory := t.TempDir()
	store, err := document.OpenPublicationStore(directory)
	testcheck.NoError(t, err)
	defer store.Close()
	publisher := &lostPublicationReply{PublicationStore: store}
	config.Publisher = publisher
	app, err := document.Open(ctx, config)
	testcheck.NoError(t, err)
	t.Cleanup(func() { _ = app.Close(context.Background()) })
	const taskID = "publication?original/+&version"
	token := strings.Repeat("p", 32)
	taskQuery := url.Values{"id": {taskID}}.Encode()
	get := func(app document.App, path, credential string) *httptest.ResponseRecorder {
		t.Helper()
		handler, err := app.Handler(document.HTTPConfig{ApplicationToken: token})
		testcheck.NoError(t, err)
		request := httptest.NewRequestWithContext(ctx, http.MethodGet, path, nil)
		if credential != "" {
			request.Header.Set("Authorization", "Bearer "+credential)
		}
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response
	}
	taskView := func(app document.App) document.TaskView {
		t.Helper()
		response := get(app, "/api/tasks?"+taskQuery, token)
		var view document.TaskView
		if err := jsonv1.Unmarshal(response.Body.Bytes(), &view); err != nil || response.Code != http.StatusOK || view.ID != taskID {
			t.Fatalf("task view status %d, task %+v, error %v", response.Code, view, err)
		}
		return view
	}
	queued, _, err := app.Queue(ctx, taskID, "hello.md")
	if err != nil || queued.Definition.Publication == nil {
		t.Fatalf("publication intent was not captured: %+v, %v", queued, err)
	}
	command := queued.Definition.Publication.CommandID
	pending, err := app.Run(ctx, taskID)
	if !errors.Is(err, document.ErrTaskOutcomeUnknown) || !errors.Is(err, io.ErrUnexpectedEOF) || pending.State != document.Publishing || pending.Result != nil {
		t.Fatalf("lost reply became a business conclusion: %+v, %v", pending, err)
	}
	artifactPath := filepath.Join(directory, command.String()+".html")
	_, err = os.Stat(artifactPath)
	testcheck.NoError(t, err)
	if view := taskView(app); view.Result != nil {
		t.Fatal("an unsettled publication exposed a download")
	}
	if response := get(app, "/api/publication?"+taskQuery, token); response.Code != http.StatusNotFound {
		t.Fatalf("unsettled download status = %d", response.Code)
	}
	blocked := beginUpdate(ctx, t, app, "unsettled-publication", "2", document.ConverterBlocked)
	if len(blocked.BlockingTasks) != 1 || blocked.BlockingTasks[0].ID != taskID ||
		blocked.BlockingTasks[0].State != document.Publishing || blocked.BlockingTasks[0].RunStatus != document.TaskOutcomeUnknown {
		t.Fatalf("unsettled publication dropped the original binding: %+v", blocked)
	}
	testcheck.ErrorIs(t, app.Cancel(ctx, taskID), document.ErrTaskOutcomeUnknown, "cancellation erased a dispatched publication")
	testcheck.ErrorIs(t, app.Close(ctx), nil, "the original execution had already exited")
	restored, err := document.Open(ctx, config)
	testcheck.NoError(t, err)
	defer restored.Close(context.Background())
	publisher.observeReply = func(receipt document.PublicationReceipt) document.PublicationReceipt {
		receipt.Bytes++
		return receipt
	}
	wrong, err := restored.Run(ctx, taskID)
	if !errors.Is(err, document.ErrTaskOutcomeUnknown) || wrong.State != document.Publishing || taskView(restored).Result != nil {
		t.Fatalf("a different receipt changed the original publication: %+v, %v", wrong, err)
	}
	recovering, cancel := context.WithCancel(ctx)
	defer cancel()
	publisher.observeReply = func(receipt document.PublicationReceipt) document.PublicationReceipt {
		cancel()
		return receipt
	}
	observed, err := restored.Run(recovering, taskID)
	if err != nil || observed.State != document.Completed || observed.Result == nil || observed.Result.Publication == nil {
		t.Fatalf("did not settle from the original artifact receipt: %+v, %v", observed, err)
	}
	if publisher.calls != 1 || observed.Definition.Publication.CommandID != command || observed.Submission != queued.Submission {
		t.Fatal("recovery reissued the original effect or changed its identity")
	}
	content, err := os.ReadFile(artifactPath)
	testcheck.NoError(t, err)
	published := observed.Result.Publication
	result, err := jsonv1.Marshal(observed.Result)
	if err != nil || published.Digest != framevalue.Hash(content) || published.Bytes != int64(len(content)) ||
		len(content) <= controlFrameBytes || len(result) >= controlFrameBytes || observed.Result.Converted.HTML != "" {
		t.Fatalf("task result lost the external artifact or re-embedded its bytes: %v, %v", published, err)
	}
	completed := taskView(restored)
	if completed.Result == nil || completed.Result.Publication == nil || completed.Result.Publication.PublicationReceipt != *published {
		t.Fatal("the completed result did not project the original downloadable artifact")
	}
	download := completed.Result.Publication
	if response := get(restored, download.Path, ""); response.Code != http.StatusUnauthorized {
		t.Fatalf("a bare download reference granted access: %d", response.Code)
	}
	if response := get(restored, download.Path+"&"+taskQuery, token); response.Code != http.StatusBadRequest {
		t.Fatalf("ambiguous download status = %d", response.Code)
	}
	response := get(restored, download.Path, token)
	disposition, params, err := mime.ParseMediaType(response.Header().Get("Content-Disposition"))
	if response.Code != http.StatusOK || !bytes.Equal(response.Body.Bytes(), content) || err != nil ||
		disposition != "attachment" || params["filename"] != download.Filename ||
		response.Header().Get("Cache-Control") != "no-store" || response.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("download status %d, headers %v, bytes %d, error %v", response.Code, response.Header(), response.Body.Len(), err)
	}
	content[0] ^= 1
	testcheck.NoError(t, os.WriteFile(artifactPath, content, 0o600))
	response = get(restored, download.Path, token)
	if response.Code != http.StatusInternalServerError || response.Header().Get("Content-Disposition") != "" || response.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("changed artifact escaped integrity checks: %d, %v", response.Code, response.Header())
	}
	afterRead := taskView(restored)
	if afterRead.State != document.Completed || afterRead.Result == nil || afterRead.Result.Publication == nil ||
		afterRead.Result.Publication.PublicationReceipt != *published || publisher.calls != 1 {
		t.Fatal("a data-plane failure rewrote the business conclusion")
	}
	beginUpdate(ctx, t, restored, "settled-publication", "2", document.ConverterReady)
	testcheck.NoError(t, os.WriteFile(filepath.Join(config.DocumentsDirectory, "untitled.md"), []byte("Body without a title."), 0o600))
	const rejected = "rejected-publication"
	_, _, err = restored.Queue(ctx, rejected, "untitled.md")
	testcheck.NoError(t, err)
	denied, err := restored.Run(ctx, rejected)
	if !errors.Is(err, document.ErrPublicationRefused) || denied.State != document.Failed || publisher.calls != 1 {
		t.Fatalf("validation failed to stop publication: %+v, %v", denied, err)
	}
}

func TestQueuedPublicationFollowsTheOriginalDirectory(t *testing.T) {
	initial, config, ctx := application(t)
	testcheck.NoError(t, initial.Close(ctx))
	withPublisher := func(path string, work func(document.App, *document.PublicationStore)) {
		t.Helper()
		store, err := document.OpenPublicationStore(path)
		testcheck.NoError(t, err)
		defer func() {
			testcheck.Check(t, store.Close())
		}()
		config.Publisher = store
		app, err := document.Open(ctx, config)
		testcheck.NoError(t, err)
		defer func() {
			testcheck.Check(t, app.Close(ctx))
		}()
		work(app, store)
	}
	base := t.TempDir()
	path, moved := filepath.Join(base, "publications"), filepath.Join(base, "moved")
	const id = "original-publication"
	var command framevalue.Digest
	withPublisher(path, func(app document.App, _ *document.PublicationStore) {
		task, _, err := app.Queue(ctx, id, "hello.md")
		testcheck.NoError(t, err)
		command = task.Definition.Publication.CommandID
	})
	testcheck.NoError(t, os.Rename(path, moved))
	withPublisher(path, func(app document.App, store *document.PublicationStore) {
		if task, err := app.Run(ctx, id); err == nil || task.State != document.Queued {
			t.Errorf("replacement directory took over a queued publication: state=%s error=%v", task.State, err)
		}
		if _, err := store.Receipt(ctx, command); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("replacement directory received the external effect: %v", err)
		}
	})
	withPublisher(moved, func(app document.App, store *document.PublicationStore) {
		task, err := app.Run(ctx, id)
		if err != nil || task.State != document.Completed {
			t.Fatalf("original publisher could not finish the task: state=%s error=%v", task.State, err)
		}
		if receipt, err := store.Receipt(ctx, command); err != nil || receipt != *task.Result.Publication {
			t.Errorf("task lost its original publisher receipt: %+v, %v", receipt, err)
		}
	})
}

func TestPublicationStoreFirstOpenEstablishesOneIdentity(t *testing.T) {
	dir := t.TempDir()
	start := make(chan struct{})
	var identities [8]framevalue.Digest
	var opens sync.WaitGroup
	for i := range identities {
		opens.Go(func() {
			<-start
			store, err := document.OpenPublicationStore(dir)
			if err != nil {
				t.Error(err)
				return
			}
			identities[i] = store.Identity()
			testcheck.Check(t, store.Close())
		})
	}
	close(start)
	opens.Wait()
	for _, id := range identities {
		if id.IsZero() || id != identities[0] {
			t.Fatalf("concurrent opens identified different publishers: %v", identities)
		}
	}
	files, err := os.ReadDir(dir)
	if err != nil || len(files) != 1 {
		t.Fatalf("unexpected initial directory contents: %v, %v", files, err)
	}
	testcheck.NoError(t, os.Truncate(filepath.Join(dir, files[0].Name()), 0))
	if store, err := document.OpenPublicationStore(dir); err == nil {
		_ = store.Close()
		t.Fatal("an incomplete identity created a replacement publisher")
	}
}

func TestCancelledPublicationKeepsPartialBytesPrivate(t *testing.T) {
	dir := t.TempDir()
	publisher, err := document.OpenPublicationStore(dir)
	testcheck.NoError(t, err)
	defer publisher.Close()
	before, err := os.ReadDir(dir)
	testcheck.NoError(t, err)
	id := framevalue.Hash([]byte("original-publication"))
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	_, err = publisher.Publish(ctx, id, &cancelledArtifact{cancel: cancel})
	testcheck.ErrorIs(t, err, context.Canceled, "cancelled publication did not preserve its cause")
	_, err = publisher.Receipt(t.Context(), id)
	testcheck.ErrorIs(t, err, os.ErrNotExist, "partial bytes became a valid artifact")
	files, err := os.ReadDir(dir)
	if err != nil || !slices.EqualFunc(files, before, func(a, b os.DirEntry) bool { return a.Name() == b.Name() }) {
		t.Fatalf("publication retained partial files: %v, %v", files, err)
	}
}

type cancelledArtifact struct{ cancel context.CancelFunc }

func (a *cancelledArtifact) Read(buffer []byte) (int, error) {
	a.cancel()
	return copy(buffer, "incomplete"), nil
}
