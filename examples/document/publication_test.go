package document_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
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
