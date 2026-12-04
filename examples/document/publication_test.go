package document_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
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

	"github.com/Tangerg/frame/examples/document"
	"github.com/Tangerg/frame/sdk/go/value"
)

type lostPublicationReply struct {
	*document.PublicationStore
	calls        int
	observeReply func(document.PublicationReceipt) document.PublicationReceipt
}

type queuePublisher struct {
	*document.PublicationStore
	capturing func()
}

func (p *queuePublisher) Identity() value.Digest {
	if p.capturing != nil {
		p.capturing()
	}
	return p.PublicationStore.Identity()
}

func TestConcurrentQueueReservesOneOriginalSubmission(t *testing.T) {
	initial, config, ctx := application(t)
	if err := initial.Close(ctx); err != nil {
		t.Fatal(err)
	}
	store, err := document.OpenPublicationStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	publisher := &queuePublisher{PublicationStore: store}
	config.Publisher = publisher
	app, err := document.Open(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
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
	if err := initial.Close(ctx); err != nil {
		t.Fatal(err)
	}
	publisher, err := document.OpenPublicationStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer publisher.Close()
	config.Publisher = publisher
	app, err := document.Open(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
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
		if _, _, err := app.Queue(ctx, id, "hello.md"); err != nil {
			t.Fatal(err)
		}
		task, err := app.Run(ctx, id)
		if err != nil || task.State != document.Completed || task.Result == nil || task.Result.Publication == nil {
			t.Fatalf("ordered task did not publish: %+v, %v", task, err)
		}
	}
	publish("with-both-validators")
	if !slices.Equal(called, []string{first, last}) {
		t.Fatalf("installation order replaced host validator order: %v", called)
	}
	if err := app.Host.Uninstall(ctx, first); err != nil {
		t.Fatal(err)
	}
	if err := app.Host.WaitRetired(ctx, first); err != nil {
		t.Fatal(err)
	}
	called = nil
	publish("after-early-validator-retired")
	if !slices.Equal(called, []string{last}) {
		t.Fatalf("next task used a retired validator: %v", called)
	}
}

func (p *lostPublicationReply) Publish(ctx context.Context, command value.Digest, content io.Reader) (document.PublicationReceipt, error) {
	p.calls++
	receipt, err := p.PublicationStore.Publish(ctx, command, content)
	return receipt, errors.Join(io.ErrUnexpectedEOF, err)
}

func (p *lostPublicationReply) Receipt(ctx context.Context, command value.Digest) (document.PublicationReceipt, error) {
	receipt, err := p.PublicationStore.Receipt(ctx, command)
	if err == nil && p.observeReply != nil {
		receipt = p.observeReply(receipt)
	}
	return receipt, err
}

func TestPublishedArtifactSurvivesAReplyLossAndHostReopen(t *testing.T) {
	initial, config, ctx := application(t)
	if err := initial.Close(ctx); err != nil {
		t.Fatal(err)
	}
	const controlFrameBytes = 1 << 20
	source := "# Published\n" + strings.Repeat("a", controlFrameBytes)
	if err := os.WriteFile(filepath.Join(config.DocumentsDirectory, "hello.md"), []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	directory := t.TempDir()
	store, err := document.OpenPublicationStore(directory)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	publisher := &lostPublicationReply{PublicationStore: store}
	config.Publisher = publisher
	app, err := document.Open(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = app.Close(context.Background()) })
	const taskID = "publication?original/+&version"
	token := strings.Repeat("p", 32)
	taskQuery := url.Values{"id": {taskID}}.Encode()
	get := func(app *document.App, path, credential string) *httptest.ResponseRecorder {
		t.Helper()
		handler, err := app.Handler(document.HTTPConfig{ApplicationToken: token})
		if err != nil {
			t.Fatal(err)
		}
		request := httptest.NewRequestWithContext(ctx, http.MethodGet, path, nil)
		if credential != "" {
			request.Header.Set("Authorization", "Bearer "+credential)
		}
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response
	}
	taskView := func(app *document.App) document.TaskView {
		t.Helper()
		response := get(app, "/api/tasks?"+taskQuery, token)
		var view document.TaskView
		if err := json.Unmarshal(response.Body.Bytes(), &view); err != nil || response.Code != http.StatusOK || view.ID != taskID {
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
	if _, err := os.Stat(artifactPath); err != nil {
		t.Fatal(err)
	}
	if view := taskView(app); view.Result != nil {
		t.Fatal("an unsettled publication exposed a download")
	}
	if response := get(app, "/api/publication?"+taskQuery, token); response.Code != http.StatusNotFound {
		t.Fatalf("unsettled download status = %d", response.Code)
	}
	blocked := beginUpdate(t, ctx, app, "unsettled-publication", "2", document.ConverterBlocked)
	if len(blocked.BlockingTasks) != 1 || blocked.BlockingTasks[0].ID != taskID ||
		blocked.BlockingTasks[0].State != document.Publishing || blocked.BlockingTasks[0].RunStatus != document.TaskOutcomeUnknown {
		t.Fatalf("unsettled publication dropped the original binding: %+v", blocked)
	}
	if err := app.Cancel(ctx, taskID); !errors.Is(err, document.ErrTaskOutcomeUnknown) {
		t.Fatalf("cancellation erased a dispatched publication: %v", err)
	}
	if err := app.Close(ctx); err != nil {
		t.Fatalf("the original execution had already exited: %v", err)
	}
	restored, err := document.Open(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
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
	if err != nil {
		t.Fatal(err)
	}
	published := observed.Result.Publication
	result, err := json.Marshal(observed.Result)
	if err != nil || published.Digest != value.Hash(content) || published.Bytes != int64(len(content)) ||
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
	if err := os.WriteFile(artifactPath, content, 0600); err != nil {
		t.Fatal(err)
	}
	response = get(restored, download.Path, token)
	if response.Code != http.StatusInternalServerError || response.Header().Get("Content-Disposition") != "" || response.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("changed artifact escaped integrity checks: %d, %v", response.Code, response.Header())
	}
	afterRead := taskView(restored)
	if afterRead.State != document.Completed || afterRead.Result == nil || afterRead.Result.Publication == nil ||
		afterRead.Result.Publication.PublicationReceipt != *published || publisher.calls != 1 {
		t.Fatal("a data-plane failure rewrote the business conclusion")
	}
	beginUpdate(t, ctx, restored, "settled-publication", "2", document.ConverterReady)
	if err := os.WriteFile(filepath.Join(config.DocumentsDirectory, "untitled.md"), []byte("Body without a title."), 0600); err != nil {
		t.Fatal(err)
	}
	const rejected = "rejected-publication"
	if _, _, err := restored.Queue(ctx, rejected, "untitled.md"); err != nil {
		t.Fatal(err)
	}
	denied, err := restored.Run(ctx, rejected)
	if !errors.Is(err, document.ErrPublicationRefused) || denied.State != document.Failed || publisher.calls != 1 {
		t.Fatalf("validation failed to stop publication: %+v, %v", denied, err)
	}
}

func TestQueuedPublicationFollowsTheOriginalDirectory(t *testing.T) {
	initial, config, ctx := application(t)
	if err := initial.Close(ctx); err != nil {
		t.Fatal(err)
	}
	withPublisher := func(path string, work func(*document.App, *document.PublicationStore)) {
		t.Helper()
		store, err := document.OpenPublicationStore(path)
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			if err := store.Close(); err != nil {
				t.Error(err)
			}
		}()
		config.Publisher = store
		app, err := document.Open(ctx, config)
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			if err := app.Close(ctx); err != nil {
				t.Error(err)
			}
		}()
		work(app, store)
	}
	base := t.TempDir()
	path, moved := filepath.Join(base, "publications"), filepath.Join(base, "moved")
	const id = "original-publication"
	var command value.Digest
	withPublisher(path, func(app *document.App, _ *document.PublicationStore) {
		task, _, err := app.Queue(ctx, id, "hello.md")
		if err != nil {
			t.Fatal(err)
		}
		command = task.Definition.Publication.CommandID
	})
	if err := os.Rename(path, moved); err != nil {
		t.Fatal(err)
	}
	withPublisher(path, func(app *document.App, store *document.PublicationStore) {
		if task, err := app.Run(ctx, id); err == nil || task.State != document.Queued {
			t.Errorf("replacement directory took over a queued publication: state=%s error=%v", task.State, err)
		}
		if _, err := store.Receipt(ctx, command); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("replacement directory received the external effect: %v", err)
		}
	})
	withPublisher(moved, func(app *document.App, store *document.PublicationStore) {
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
	var identities [8]value.Digest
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
			if err := store.Close(); err != nil {
				t.Error(err)
			}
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
	if err := os.Truncate(filepath.Join(dir, files[0].Name()), 0); err != nil {
		t.Fatal(err)
	}
	if store, err := document.OpenPublicationStore(dir); err == nil {
		_ = store.Close()
		t.Fatal("an incomplete identity created a replacement publisher")
	}
}

func TestCancelledPublicationKeepsPartialBytesPrivate(t *testing.T) {
	dir := t.TempDir()
	publisher, err := document.OpenPublicationStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer publisher.Close()
	before, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	id := value.Hash([]byte("original-publication"))
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	if _, err := publisher.Publish(ctx, id, &cancelledArtifact{cancel: cancel}); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled publication did not preserve its cause: %v", err)
	}
	if _, err := publisher.Receipt(t.Context(), id); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("partial bytes became a valid artifact: %v", err)
	}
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
