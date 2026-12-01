package document_test

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/Tangerg/frame"
	"github.com/Tangerg/frame/examples/document"
	framehost "github.com/Tangerg/frame/host"
	"github.com/Tangerg/frame/internal/retirement"
	"github.com/Tangerg/frame/sqlite"
	"github.com/Tangerg/frame/value"
)

func TestConverterUpdateKeepsOriginalTaskInstanceAndSettlement(t *testing.T) {
	app, _, ctx := application(t)
	cleanupStarted, cleanupRelease := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(cleanupRelease) })
	t.Cleanup(unblock)
	var consumerID string
	plugin, err := framehost.Define(framehost.Definition{
		Revision: value.Hash([]byte("document-update-consumer")),
		Units: []framehost.Unit{{
			Declaration: framehost.UnitDeclaration{
				ID: "consumer", Profile: framehost.NativeGo,
				Imports: []framehost.ImportDeclaration{{Slot: "converter", Contract: app.Contracts.Converters.Ref()}},
			},
			Setup: func(_ context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
				consumerID = setup.InstanceID()
				_, err := setup.Cleanup("consumer connection", func() error {
					close(cleanupStarted)
					<-cleanupRelease
					return nil
				})
				return nil, err
			},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	consumer, err := app.Host.Install(ctx, framehost.InstallationConfig{ID: "dependent", Plugin: plugin, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := app.Host.ActivateUnit(ctx, "", consumer.Unit("consumer")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := app.Queue(ctx, "retained", "hello.md"); err != nil {
		t.Fatal(err)
	}
	const id = "converter-update"
	blocked := beginUpdate(t, ctx, app, id, "2", document.ConverterBlocked)
	if len(blocked.BlockingTasks) != 1 || blocked.BlockingTasks[0].ID != "retained" ||
		!slices.ContainsFunc(blocked.Diagnostics.Instances, func(instance retirement.Instance) bool {
			return slices.Contains(instance.ConsumerInstances, consumerID)
		}) {
		t.Fatalf("status lost the original task or consumer: %+v", blocked)
	}
	if _, _, err := app.Queue(ctx, "during-drain", "hello.md"); !errors.Is(err, framehost.ErrInUse) {
		t.Fatalf("a new task extended the drain: %v", err)
	}
	if repeated, err := app.BeginConverterUpdate(ctx, document.ConverterUpdateRequest{ID: id, Revision: "2", Path: "hello.md"}); err != nil ||
		repeated.Phase != document.ConverterBlocked {
		t.Fatalf("reobserving begin retried the original change: %+v %v", repeated, err)
	}
	if _, err := app.BeginConverterUpdate(ctx, document.ConverterUpdateRequest{ID: id, Revision: "1", Path: "hello.md"}); !errors.Is(err, sqlite.ErrConflict) {
		t.Fatalf("same ID changed its original request: %v", err)
	}
	task, err := app.Run(ctx, "retained")
	if err != nil || task.State != document.Completed {
		t.Fatalf("could not settle the original task: %+v %v", task, err)
	}
	installation, ok := app.Host.Installation("converter")
	if !ok {
		t.Fatal("converter installation is missing")
	}
	grant, err := app.Host.Admission().OpenScope(ctx, "external-use")
	if err != nil {
		t.Fatal(err)
	}
	use, err := app.Host.AcquireUnit(ctx, installation.Unit("converter"), framehost.UseConfig{
		Owner: frame.NewLifetime(ctx), Scope: grant, Realm: "external-realm",
	})
	if err != nil {
		t.Fatal(err)
	}
	proof, err := use.Close(ctx)
	if err != nil || !proof.Released {
		t.Fatalf("original durable Use did not settle: %+v %v", proof, err)
	}
	if _, err := app.ContinueConverterUpdate(ctx, id); err != nil {
		t.Fatal(err)
	}
	select {
	case <-cleanupStarted:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	draining := waitConverterUpdate(t, ctx, app, id, document.ConverterRetiring)
	if draining.Commit != framehost.Committed || draining.Readiness != nil ||
		!slices.Contains(draining.OriginalInstances, consumerID) || slices.Contains(draining.RetiredInstances, consumerID) ||
		!slices.ContainsFunc(draining.Diagnostics.Instances, func(instance retirement.Instance) bool {
			return instance.ID == consumerID && instance.Close != nil && slices.Contains(instance.Close.Pending, "consumer connection")
		}) {
		t.Fatalf("the original live cleanup was reported as settled: %+v", draining)
	}
	if _, _, err := app.Queue(ctx, "premature", "hello.md"); !errors.Is(err, framehost.ErrInUse) {
		t.Fatalf("a task selected the replacement before readiness: %v", err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	failedRead, err := app.ConverterUpdate(canceled, id)
	if err != nil || len(failedRead.Diagnostics.Errors) == 0 || failedRead.Phase != document.ConverterRetiring ||
		app.Host.Admission().RecoveryError() != nil {
		t.Fatalf("a failed observation changed the original update: %+v %v", failedRead, err)
	}
	unblock()
	ready := waitConverterUpdate(t, ctx, app, id, document.ConverterReady)
	if len(ready.OriginalInstances) != 2 || !slices.Equal(ready.RetiredInstances, ready.OriginalInstances) ||
		ready.Readiness == nil || ready.Readiness.Title != "Original" || ready.Readiness.Source != task.Definition.Source ||
		!slices.Equal(ready.TaskSettlements, []document.TaskSettlement{{ID: "retained", State: document.Completed}}) ||
		!slices.ContainsFunc(ready.Diagnostics.Uses, func(record retirement.Use) bool {
			return record.ID == use.ID() && record.HostRelease != nil && record.HostRelease.CloseID == proof.ID
		}) {
		t.Fatalf("status lost retirement, settlement or the real query: %+v", ready)
	}
}

func TestConverterContinuationKeepsItsOriginalExpectedRecord(t *testing.T) {
	app, _, ctx := application(t)
	if _, _, err := app.Queue(ctx, "retained", "hello.md"); err != nil {
		t.Fatal(err)
	}
	blocked := beginUpdate(t, ctx, app, "stale-update", "2", document.ConverterBlocked)
	if err := app.Cancel(ctx, "retained"); err != nil {
		t.Fatal(err)
	}
	if err := app.Host.Disable(ctx, "converter"); err != nil {
		t.Fatal(err)
	}
	if _, err := app.ContinueConverterUpdate(ctx, blocked.ID); err != nil {
		t.Fatal(err)
	}
	failed := waitConverterUpdate(t, ctx, app, blocked.ID, document.ConverterFailed)
	current, ok := app.Host.Installation("converter")
	if !ok || current.Enabled || failed.Commit != framehost.NotCommitted || len(failed.OriginalInstances) != 0 || failed.Readiness != nil {
		t.Fatalf("continuation replaced its original expected record: %+v %+v", current, failed)
	}
}

func beginUpdate(t *testing.T, ctx context.Context, app *document.App, id string, revision document.ConverterRevision, phase document.ConverterUpdatePhase) document.ConverterUpdateView {
	t.Helper()
	if _, err := app.BeginConverterUpdate(ctx, document.ConverterUpdateRequest{ID: id, Revision: revision, Path: "hello.md"}); err != nil {
		t.Fatal(err)
	}
	return waitConverterUpdate(t, ctx, app, id, phase)
}

func waitConverterUpdate(t *testing.T, ctx context.Context, app *document.App, id string, phase document.ConverterUpdatePhase) document.ConverterUpdateView {
	t.Helper()
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	for {
		update, err := app.ConverterUpdate(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if update.Phase == phase {
			return update
		}
		if update.Phase == document.ConverterFailed || update.Phase == document.ConverterReady {
			t.Fatalf("converter update reached %s while waiting for %s: %+v", update.Phase, phase, update)
		}
		select {
		case <-ticker.C:
		case <-ctx.Done():
			t.Fatalf("converter update remained %s while waiting for %s: %+v", update.Phase, phase, update)
		}
	}
}
