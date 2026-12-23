package native

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Tangerg/frame/examples/document"
	"github.com/Tangerg/frame/internal/testcheck"
	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/sdk/go"
	"github.com/Tangerg/frame/sdk/go/value"
)

const expectedArticle = "<article>MEMO\nHELLO &lt;WORLD&gt;\n</article>"

func TestAuthoredViewReleasesWithItsOwner(t *testing.T) {
	workbench, _, output, reference, ctx := authorWorkbench(t)
	prepared, err := workbench.Prepare(ctx)
	testcheck.NoError(t, err)
	owner := authorOwner(t)
	view, err := prepared.Acquire(ctx, owner, reference)
	testcheck.NoError(t, err)
	testcheck.NoError(t, view.WithReader(ctx, func(_ context.Context, reader io.Reader) error {
		content, err := io.ReadAll(reader)
		if err == nil && string(content) != expectedArticle {
			return errors.New("view lost its original content")
		}
		return err
	}))
	if outcome, err := owner.Close(ctx); err != nil || !outcome.Released {
		t.Fatalf("original owner close: %+v, %v", outcome, err)
	}
	assertDirectoryEmpty(t, output)
	testcheck.ErrorIs(t, view.WithReader(ctx, func(context.Context, io.Reader) error {
		t.Fatal("view read a released resource")
		return nil
	}), frame.ErrClosed, "view outlived its original Use")
}

func TestAuthoredResourceCancellationJoinsTheOriginalReader(t *testing.T) {
	workbench, _, output, reference, ctx := authorWorkbench(t)
	prepared, err := workbench.Prepare(ctx)
	testcheck.NoError(t, err)
	owner := authorOwner(t)
	view, err := prepared.Acquire(ctx, owner, reference)
	testcheck.NoError(t, err)
	entered, cancelled, finish := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var finishOnce sync.Once
	releaseReader := func() { finishOnce.Do(func() { close(finish) }) }
	defer releaseReader()
	result := make(chan error, 1)
	go func() {
		result <- view.WithReader(ctx, func(borrowed context.Context, reader io.Reader) error {
			close(entered)
			<-borrowed.Done()
			data, err := io.ReadAll(reader)
			if err != nil || len(data) == 0 {
				return errors.Join(errors.New("resource closed before its reader joined"), err)
			}
			close(cancelled)
			<-finish
			return context.Cause(borrowed)
		})
	}()
	testcheck.Await(t, ctx, entered, "entered")
	cause := errors.New("author cancelled its preview")
	exit := owner.BeginClose(cause)
	select {
	case <-cancelled:
	case err := <-result:
		t.Fatalf("reader ended without original cancellation: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if exit.Outcome().Released {
		t.Fatal("owner released while its original reader was still active")
	}
	testcheck.ErrorIs(t, view.WithReader(ctx, func(context.Context, io.Reader) error { return nil }), frame.ErrClosed, "closed admission accepted a new resource reader")
	releaseReader()
	testcheck.ErrorIs(t, <-result, cause, "original cancellation cause was lost")
	if outcome, err := exit.WaitReleased(ctx); err != nil || !outcome.Released {
		t.Fatalf("original reader did not join: %+v, %v", outcome, err)
	}
	assertDirectoryEmpty(t, output)
}

func TestAuthoredMultiPointCaptureRefusesAChangedValidatorSet(t *testing.T) {
	workbench, _, output, reference, ctx := authorWorkbench(t)
	prepared, err := workbench.Prepare(ctx)
	testcheck.NoError(t, err)
	point := workbench.Contracts().Validators
	addition, err := frame.Define(frame.Definition{Revision: value.Hash([]byte("authoring/extra-validator/1")), Units: []frame.Unit{{
		Declaration: frame.UnitDeclaration{ID: "validation", Profile: frame.NativeGo, Exports: []frame.ExportDeclaration{{Name: "extra", Contract: point.Ref()}}},
		Setup: func(context.Context, frame.Setup) ([]frame.ExportValue, error) {
			return []frame.ExportValue{frame.Offer("extra", point).Value(document.ValidatorMetadata{Name: "extra", Order: 30}, document.Validator(func(context.Context, document.Converted) ([]document.Diagnostic, error) { return nil, nil }))}, nil
		},
	}}})
	testcheck.NoError(t, err)
	_, err = workbench.Host().Install(ctx, framehost.InstallationConfig{ID: "additional-validator", Plugin: addition, Enabled: true})
	testcheck.NoError(t, err)
	testcheck.NoError(t, activateExport(ctx, workbench.Host(), frame.ExportRef{InstallationID: "additional-validator", Release: addition.Revision(), UnitID: "validation", Export: "extra", Contract: point.Ref()}))
	if view, err := prepared.Acquire(ctx, authorOwner(t), reference); !errors.Is(err, framehost.ErrStaleBinding) || view != nil {
		t.Fatalf("stale multi-Point decision reached conversion: view=%v, %v", view, err)
	}
	assertDirectoryEmpty(t, output)
}

func TestAuthoredFileReaderRejectsAChangedSourceRevision(t *testing.T) {
	workbench, config, output, reference, ctx := authorWorkbench(t)
	prepared, err := workbench.Prepare(ctx)
	testcheck.NoError(t, err)
	testcheck.NoError(t, os.WriteFile(filepath.Join(config.SourceDirectory, reference.Path), []byte("another revision"), 0600))
	if view, err := prepared.Acquire(ctx, authorOwner(t), reference); !errors.Is(err, document.ErrSourceChanged) || view != nil {
		t.Fatalf("FileReader consumed a different source revision: view=%v, %v", view, err)
	}
	assertDirectoryEmpty(t, output)
	testcheck.ErrorIs(t, workbench.Host().Uninstall(ctx, Installation, nil), nil, "failed original acquisition retained an unused binding")
}

func authorContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func authorFiles(t *testing.T) (Configuration, string, document.DocumentRef) {
	t.Helper()
	config := Configuration{SourceDirectory: t.TempDir()}
	template := []byte("<article>{{content}}</article>")
	testcheck.NoError(t, os.WriteFile(filepath.Join(config.SourceDirectory, "template.html"), template, 0600))
	config.Template = document.DocumentRef{Path: "template.html", Revision: value.Hash(template)}
	text := []byte("Memo\nHello <world>\n")
	testcheck.NoError(t, os.WriteFile(filepath.Join(config.SourceDirectory, "memo.txt"), text, 0600))
	return config, t.TempDir(), document.DocumentRef{Path: "memo.txt", Revision: value.Hash(text)}
}

func authorWorkbench(t *testing.T) (Workbench, Configuration, string, document.DocumentRef, context.Context) {
	t.Helper()
	ctx := authorContext(t)
	config, output, reference := authorFiles(t)
	workbench, err := Open(ctx, config, output)
	testcheck.NoError(t, err)
	t.Cleanup(func() { testcheck.Check(t, workbench.Close(authorContext(t))) })
	return workbench, config, output, reference, ctx
}

func authorOwner(t *testing.T) frame.Lifetime {
	t.Helper()
	owner := frame.NewLifetime(context.Background())
	t.Cleanup(func() {
		_, err := owner.Close(authorContext(t))
		testcheck.Check(t, err)
	})
	return owner
}

func assertDirectoryEmpty(t *testing.T, path string) {
	t.Helper()
	files, err := os.ReadDir(path)
	if err != nil || len(files) != 0 {
		t.Fatalf("original resource directory is not empty: entries=%d, %v", len(files), err)
	}
}

func TestAuthoredConverterImportsFilesAndReturnsAnOwnedResource(t *testing.T) {
	workbench, config, output, reference, ctx := authorWorkbench(t)
	testcheck.NoError(t, os.WriteFile(filepath.Join(config.SourceDirectory, config.Template.Path), []byte("changed"), 0600))
	prepared, err := workbench.Prepare(ctx)
	testcheck.NoError(t, err)
	view, err := prepared.Acquire(ctx, authorOwner(t), reference)
	testcheck.NoError(t, err)
	report := view.Report()
	if report.Source != reference || report.Title != "Memo" || len(report.Diagnostics) != 1 || report.Diagnostics[0].Rule != "title" {
		t.Fatalf("authored converter/validators did not run: %+v", report)
	}
	report.Diagnostics[0].Rule = "changed"
	binding := view.Binding()
	if len(binding.Roots) != 3 || len(binding.Units) != 3 {
		t.Fatalf("one capture did not retain the converter, two validators and file import: %+v", binding)
	}
	testcheck.ErrorIs(t, workbench.Host().Uninstall(ctx, Installation, nil), framehost.ErrInUse, "live resource did not retain its providers")
	testcheck.NoError(t, view.WithReader(ctx, func(_ context.Context, reader io.Reader) error {
		data, err := io.ReadAll(reader)
		if err == nil && string(data) != expectedArticle {
			t.Fatalf("original template or escaped content changed: %q", data)
		}
		return err
	}))
	testcheck.NoError(t, view.Close(ctx))
	testcheck.ErrorIs(t, view.WithReader(ctx, func(context.Context, io.Reader) error { return nil }), frame.ErrClosed, "resource escaped the closed Use")
	testcheck.Equal(t, view.Report().Diagnostics[0].Rule, "title", "closed view lost its original report")
	assertDirectoryEmpty(t, output)
	testcheck.ErrorIs(t, workbench.Host().Uninstall(ctx, Installation, nil), nil, "closed resource still blocked installation retirement")
	testcheck.NoError(t, workbench.Host().WaitRetired(ctx, Installation))
	t.Log("authored FileReader -> Converter import, two validators, one multi-Point capture, later resource read and original release passed")
}

func TestAuthoredPartialSetupFailureCleansAndCanBeRepaired(t *testing.T) {
	ctx := authorContext(t)
	config, _, _ := authorFiles(t)
	contracts, err := document.NewContracts()
	testcheck.NoError(t, err)
	host, err := framehost.New(ctx, framehost.Config{})
	testcheck.NoError(t, err)
	t.Cleanup(func() {
		_, err := host.Close(authorContext(t))
		testcheck.Check(t, err)
	})
	testcheck.NoError(t, host.Register(contracts.Files, contracts.Converters, contracts.Validators))
	plugin, err := Plugin(contracts)
	testcheck.NoError(t, err)
	broken := config
	broken.Template.Path = "missing-template.html"
	encoded, err := json.Marshal(broken)
	testcheck.NoError(t, err)
	_, err = host.Install(ctx, framehost.InstallationConfig{ID: Installation, Plugin: plugin, Configuration: encoded, Enabled: true})
	testcheck.NoError(t, err)
	root := frame.ExportRef{InstallationID: Installation, Release: plugin.Revision(), UnitID: "converter", Export: "uppercase", Contract: contracts.Converters.Ref()}
	testcheck.ErrorIs(t, activateExport(ctx, host, root), fs.ErrNotExist, "missing template did not fail partial setup")
	for _, observed := range host.Observations() {
		if observed.Source.UnitID == "converter" {
			testcheck.NoError(t, host.WaitInstanceRetired(ctx, observed.ID))
		}
	}
	for _, observed := range host.Observations() {
		if observed.Source.UnitID != "files" || len(observed.ConsumerInstances) != 0 || len(observed.Uses) != 0 {
			t.Fatalf("failed converter retained its provider: %+v", observed)
		}
	}
	snapshot, err := host.Snapshot(ctx, "", contracts.Converters.Ref())
	testcheck.NoError(t, err)
	candidates, err := framehost.Candidates(snapshot, contracts.Converters)
	if err != nil || len(candidates) != 0 {
		t.Fatalf("partially prepared converter became public: %d candidates, %v", len(candidates), err)
	}
	encoded, err = json.Marshal(config)
	testcheck.NoError(t, err)
	testcheck.NoError(t, host.Replace(ctx, Installation, plugin, encoded, nil))
	testcheck.NoError(t, host.WaitRetired(ctx, Installation))
	if observed := host.Observations(); len(observed) != 0 {
		t.Fatalf("original file root survived configuration replacement: %+v", observed)
	}
	testcheck.ErrorIs(t, activateExport(ctx, host, root), nil, "corrected original configuration did not repair setup")
	t.Log("missing template released the file import before configuration repair and successful reactivation")
}

func TestAuthoredPollingJoinsItsOriginalCallback(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const interval = time.Minute
		var calls atomic.Int32
		entered := make(chan context.Context)
		release := make(chan struct{})
		defer close(release)
		failure := errors.New("polling source failed")
		reported := make(chan error, 1)
		poll := func(ctx context.Context) error {
			calls.Add(1)
			select {
			case entered <- ctx:
			case <-ctx.Done():
				return frame.ContextError(ctx)
			}
			// A callback may need to finish real work after observing cancellation.
			<-release
			if calls.Load() == 2 {
				return failure
			}
			return nil
		}
		unit := frame.Unit{
			Declaration: frame.UnitDeclaration{ID: "poll", Profile: frame.NativeGo},
			Setup: func(_ context.Context, setup frame.Setup) ([]frame.ExportValue, error) {
				lifetime := setup.Lifetime()
				return nil, setup.OnActivate(func(context.Context) error {
					return lifetime.Go(lifetime.Context(), func(ctx context.Context) {
						timer := time.NewTimer(interval)
						defer timer.Stop()
						for {
							select {
							case <-ctx.Done():
								return
							case <-timer.C:
							}
							if frame.ContextError(ctx) != nil {
								return
							}
							if err := poll(ctx); err != nil {
								reported <- err
								return
							}
							// Reset after completion gives a fixed delay without overlap.
							timer.Reset(interval)
						}
					})
				})
			},
		}
		plugin, err := frame.Define(frame.Definition{
			Revision: value.Hash([]byte("authored-polling")),
			Units:    []frame.Unit{unit},
		})
		testcheck.NoError(t, err)
		host, err := framehost.New(t.Context(), framehost.Config{})
		testcheck.NoError(t, err)
		t.Cleanup(func() {
			_, err := host.Close(context.Background())
			testcheck.Check(t, err)
		})
		installed, err := host.Install(t.Context(), framehost.InstallationConfig{
			ID: "poller", Plugin: plugin, Enabled: true,
		})
		testcheck.NoError(t, err)
		scope, err := host.Admission().OpenScope(t.Context(), "polling")
		testcheck.NoError(t, err)
		plan, err := host.Plan(t.Context(), framehost.PlanRequest{UnitRoots: []frame.UnitRef{installed.Unit("poll")}})
		testcheck.NoError(t, err)
		running, err := host.Start(t.Context(), scope, plan)
		testcheck.NoError(t, err)
		callbackContext := <-entered
		testcheck.ErrorIs(t, frame.ContextError(callbackContext), nil, "polling retained the finished preparation context")
		time.Sleep(3 * interval)
		testcheck.Equal(t, calls.Load(), 1, "polling overlapped its unfinished callback")
		release <- struct{}{}
		synctest.Wait()
		time.Sleep(interval - time.Nanosecond)
		testcheck.Equal(t, calls.Load(), 1, "polling delay began before the previous callback finished")
		time.Sleep(time.Nanosecond)
		callbackContext = <-entered

		canceled, cancel := context.WithCancel(t.Context())
		cancel()
		testcheck.ErrorIs(t, running.Stop(canceled), context.Canceled, "unfinished callback did not retain retirement")
		synctest.Wait()
		if frame.ContextError(callbackContext) == nil {
			t.Fatal("original callback did not observe lifetime cancellation")
		}
		stopped := make(chan error, 1)
		go func() { stopped <- running.Stop(t.Context()) }()
		synctest.Wait()
		select {
		case err := <-stopped:
			t.Fatalf("retirement completed before the callback exited: %v", err)
		default:
		}
		release <- struct{}{}
		testcheck.NoError(t, <-stopped)
		testcheck.ErrorIs(t, <-reported, failure, "polling lost the original business failure")
		testcheck.ErrorIs(t, running.Stop(t.Context()), nil, "repeated stop did not join the same retirement")
		time.Sleep(2 * interval)
		testcheck.Equal(t, calls.Load(), 2, "released polling started another callback")
	})
}

func TestClosedViewReleasesItsOriginalFileAndProviders(t *testing.T) {
	workbench, _, output, reference, ctx := authorWorkbench(t)
	prepared, err := workbench.Prepare(ctx)
	testcheck.NoError(t, err)
	view, err := prepared.Acquire(ctx, authorOwner(t), reference)
	testcheck.NoError(t, err)
	original := view.file
	var first [1]byte
	_, err = original.ReadAt(first[:], 0)
	testcheck.NoError(t, err)
	testcheck.NoError(t, view.Close(ctx))
	_, err = original.ReadAt(first[:], 0)
	testcheck.ErrorIs(t, err, os.ErrClosed, "original file descriptor remained open")
	testcheck.ErrorIs(t, workbench.Host().Uninstall(ctx, Installation, nil), nil, "released file retained its providers")
	testcheck.NoError(t, workbench.Host().WaitRetired(ctx, Installation))
	assertDirectoryEmpty(t, output)
}

func TestViewReadersHaveIndependentOffsetsAndNoFileControl(t *testing.T) {
	workbench, _, _, reference, ctx := authorWorkbench(t)
	prepared, err := workbench.Prepare(ctx)
	testcheck.NoError(t, err)
	view, err := prepared.Acquire(ctx, authorOwner(t), reference)
	testcheck.NoError(t, err)
	testcheck.ErrorIs(t, view.WithReader(ctx, nil), frame.ErrInvalid, "missing view reader")
	testcheck.NoError(t, view.WithReader(ctx, func(ctx context.Context, first io.Reader) error {
		if _, ok := first.(interface {
			Outer() (io.ReaderAt, int64, int64)
		}); ok {
			t.Fatal("borrow exposed the writable file")
		}
		var start [1]byte
		if _, err := io.ReadFull(first, start[:]); err != nil {
			return err
		}
		if err := view.WithReader(ctx, func(_ context.Context, second io.Reader) error {
			content, err := io.ReadAll(second)
			if err == nil && string(content) != expectedArticle {
				t.Fatalf("second borrow started at the first offset: %q", content)
			}
			return err
		}); err != nil {
			return err
		}
		rest, err := io.ReadAll(first)
		if err == nil && string(start[:])+string(rest) != expectedArticle {
			t.Fatalf("second borrow moved the first offset: %q", rest)
		}
		return err
	}))
}

func TestInterruptedAcquisitionClosesItsUndeliveredUse(t *testing.T) {
	cause := errors.New("validator interrupted acquisition")
	workbench, _, output, reference, ctx := authorWorkbench(t)
	point := workbench.Contracts().Validators
	plugin, err := frame.Define(frame.Definition{
		Revision: value.Hash([]byte("interrupted-acquisition")),
		Units: []frame.Unit{{
			Declaration: frame.UnitDeclaration{ID: "validation", Profile: frame.NativeGo, Exports: []frame.ExportDeclaration{{Name: "interrupt", Contract: point.Ref()}}},
			Setup: func(context.Context, frame.Setup) ([]frame.ExportValue, error) {
				return []frame.ExportValue{frame.Offer("interrupt", point).Value(document.ValidatorMetadata{Name: "interrupt"}, document.Validator(func(context.Context, document.Converted) ([]document.Diagnostic, error) {
					panic(cause)
				}))}, nil
			},
		}},
	})
	testcheck.NoError(t, err)
	_, err = workbench.Host().Install(ctx, framehost.InstallationConfig{ID: "interrupted", Plugin: plugin, Enabled: true})
	testcheck.NoError(t, err)
	root := frame.ExportRef{InstallationID: "interrupted", Release: plugin.Revision(), UnitID: "validation", Export: "interrupt", Contract: point.Ref()}
	testcheck.NoError(t, activateExport(ctx, workbench.Host(), root))
	prepared, err := workbench.Prepare(ctx)
	testcheck.NoError(t, err)
	owner := authorOwner(t)
	exited := make(chan any, 1)
	go func() {
		defer func() { exited <- recover() }()
		_, _ = prepared.Acquire(ctx, owner, reference)
		t.Error("acquisition swallowed the callback interruption")
	}()
	recovered := testcheck.Await(t, ctx, exited, "exited")
	if recovered != cause {
		t.Fatalf("acquisition changed the original interruption: %v", recovered)
	}
	testcheck.ErrorIs(t, workbench.Host().Uninstall(ctx, Installation, nil), nil, "acquisition without a returned View retained its original providers")
	testcheck.ErrorIs(t, workbench.Host().Uninstall(ctx, "interrupted", nil), nil, "acquisition retained its failed validator")
	assertDirectoryEmpty(t, output)
}

func activateExport(ctx context.Context, host framehost.Host, root frame.ExportRef) error {
	plan, err := host.Plan(ctx, framehost.PlanRequest{Roots: []frame.ExportRef{root}})
	if err != nil {
		return err
	}
	_, err = host.Activate(ctx, plan)
	return err
}

func withAuthoredReader(t *testing.T, check func(context.Context, document.FileReader, string)) {
	t.Helper()
	workbench, config, _, _, ctx := authorWorkbench(t)
	host := workbench.Host()
	source := host.DeclaredExports(workbench.Contracts().Files.Ref())[0]
	plan, err := host.Plan(ctx, framehost.PlanRequest{Roots: []frame.ExportRef{source}})
	testcheck.NoError(t, err)
	testcheck.NoError(t, host.WithUse(ctx, workbench.scope, plan, func(use framehost.Use) error {
		return framehost.BorrowExport(ctx, use, source, func(ctx context.Context, reader document.FileReader) error {
			check(ctx, reader, config.SourceDirectory)
			return nil
		})
	}))
}

func TestFileReaderVerifiesEveryByteWithinTheSourceLimit(t *testing.T) {
	withAuthoredReader(t, func(ctx context.Context, reader document.FileReader, dir string) {
		const name = "article.md"
		const split = (32 << 10) - 1
		text := strings.Repeat("a", split) + "原文"
		text += strings.Repeat("b", maxSourceBytes-len(text))
		for _, contents := range []string{"", text} {
			testcheck.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(contents), 0600))
			ref, err := reader.Reference(ctx, name)
			testcheck.NoError(t, err)
			if ref.Path != name || ref.Revision != value.Hash([]byte(contents)) {
				t.Fatalf("incorrect reference for %d bytes", len(contents))
			}
			got, err := reader.Read(ctx, ref)
			if err != nil || got != contents {
				t.Fatalf("read %d of %d bytes: %v", len(got), len(contents), err)
			}
		}
		testcheck.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(text+"!"), 0600))
		_, err := reader.Reference(ctx, name)
		testcheck.ErrorIs(t, err, frame.ErrCapacity, "oversized source was admitted")
		got, err := reader.Read(ctx, document.DocumentRef{Path: name, Revision: value.Hash([]byte(text))})
		testcheck.ErrorIs(t, err, frame.ErrCapacity, "oversized source appeared to match its prefix")
		if got != "" {
			t.Fatal("rejected read returned a partial document")
		}
	})
}

func TestAuthoredSourceAndValidationPreserveCancellation(t *testing.T) {
	withAuthoredReader(t, func(parent context.Context, reader document.FileReader, _ string) {
		reference, err := reader.Reference(parent, "memo.txt")
		testcheck.NoError(t, err)
		cause := errors.New("caller stopped the document task")
		for _, deadline := range []bool{false, true} {
			ctx, cancel := context.WithCancelCause(parent)
			category := context.Canceled
			if deadline {
				var stop context.CancelFunc
				ctx, stop = context.WithDeadlineCause(parent, time.Now().Add(-time.Second), cause)
				defer stop()
				category = context.DeadlineExceeded
			} else {
				cancel(cause)
			}
			defer cancel(nil)
			_, sourceError := reader.Read(ctx, reference)
			validator := validationRule{violatedBy: func(document.Converted) bool { t.Fatal("cancelled validation ran"); return false }}
			_, validationError := validator.validate(ctx, document.Converted{})
			for _, err := range []error{sourceError, validationError} {
				if !errors.Is(err, category) || !errors.Is(err, cause) {
					t.Fatalf("cancellation lost category or cause: %v", err)
				}
			}
		}
	})
}
