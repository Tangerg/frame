package document_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Tangerg/frame/examples/document"
	framehost "github.com/Tangerg/frame/host"
	"github.com/Tangerg/frame/value"
)

type lostPublicationReply struct {
	*document.PublicationStore
	calls int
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
	const taskID = "published-task"
	queued, _, err := app.Queue(ctx, taskID, "hello.md")
	if err != nil || queued.Definition.Publication == nil {
		t.Fatalf("publication intent was not captured: %+v, %v", queued, err)
	}
	command := queued.Definition.Publication.CommandID
	pending, err := app.Run(ctx, taskID)
	if !errors.Is(err, document.ErrTaskOutcomeUnknown) || !errors.Is(err, io.ErrUnexpectedEOF) || pending.State != document.Publishing || pending.Result != nil {
		t.Fatalf("lost reply became a business conclusion: %+v, %v", pending, err)
	}
	if _, err := app.ReplaceConverter(ctx, "2"); !errors.Is(err, framehost.ErrInUse) {
		t.Fatalf("unsettled publication dropped the original binding: %v", err)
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
	observed, err := restored.Run(ctx, taskID)
	if err != nil || observed.State != document.Completed || observed.Result == nil || observed.Result.Publication == nil {
		t.Fatalf("did not settle from the original artifact receipt: %+v, %v", observed, err)
	}
	if publisher.calls != 1 || observed.Definition.Publication.CommandID != command || observed.Submission != queued.Submission {
		t.Fatal("recovery reissued the original effect or changed its identity")
	}
	content, err := os.ReadFile(filepath.Join(directory, command.String()+".html"))
	if err != nil {
		t.Fatal(err)
	}
	published := observed.Result.Publication
	result, err := json.Marshal(observed.Result)
	if err != nil || published.Digest != value.Hash(content) || published.Bytes != int64(len(content)) ||
		len(content) <= controlFrameBytes || len(result) >= controlFrameBytes || observed.Result.Converted.HTML != "" {
		t.Fatalf("task result lost the external artifact or re-embedded its bytes: %v, %v", published, err)
	}
	retiring, err := restored.ReplaceConverter(ctx, "2")
	if err != nil {
		t.Fatalf("a settled publication still retained the old converter: %v", err)
	}
	for _, id := range retiring {
		if err := restored.Host.WaitInstanceRetired(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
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

func TestCancelledPublicationKeepsPartialBytesPrivate(t *testing.T) {
	dir := t.TempDir()
	publisher, err := document.OpenPublicationStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer publisher.Close()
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
	if err != nil || len(files) != 0 {
		t.Fatalf("publication retained partial files: %v, %v", files, err)
	}
}

type cancelledArtifact struct{ cancel context.CancelFunc }

func (a *cancelledArtifact) Read(buffer []byte) (int, error) {
	a.cancel()
	return copy(buffer, "incomplete"), nil
}
