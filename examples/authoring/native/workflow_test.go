package native

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Tangerg/frame/examples/document"
	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	"github.com/Tangerg/frame/sdk/go/value"
)

func TestAuthoredViewCopiesKeepTheOriginalFileOwner(t *testing.T) {
	workbench, _, output, reference, ctx := authorWorkbench(t)
	prepared, err := workbench.Prepare(ctx)
	testcheck.NoError(t, err)
	owner := authorOwner(t)
	view, err := prepared.Acquire(ctx, owner, reference)
	testcheck.NoError(t, err)
	copied := *view
	*view = View{}
	testcheck.NoError(t, copied.WithReader(ctx, func(_ context.Context, reader io.Reader) error {
		content, err := io.ReadAll(reader)
		if err == nil && string(content) != copied.Report().Converted.HTML {
			return errors.New("copied view lost its original content")
		}
		return err
	}))
	if outcome, err := owner.Close(ctx); err != nil || !outcome.Released {
		t.Fatalf("original owner close: %+v, %v", outcome, err)
	}
	assertDirectoryEmpty(t, output)
	testcheck.ErrorIs(t, copied.WithReader(ctx, func(context.Context, io.Reader) error {
		t.Fatal("copy read a released resource")
		return nil
	}), frame.ErrClosed, "copied view outlived its original Use")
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
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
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
	addition, err := framehost.Define(framehost.Definition{Revision: value.Hash([]byte("authoring/extra-validator/1")), Units: []framehost.Unit{{
		Declaration: framehost.UnitDeclaration{ID: "validation", Profile: framehost.NativeGo, Exports: []framehost.ExportDeclaration{{Name: "extra", Contract: point.Ref()}}},
		Setup: func(context.Context, framehost.Setup) ([]framehost.ExportValue, error) {
			return []framehost.ExportValue{framehost.Offer("extra", point).Value(document.ValidatorMetadata{Name: "extra", Order: 30}, document.Validator(func(context.Context, document.Converted) ([]document.Diagnostic, error) { return nil, nil }))}, nil
		},
	}}})
	testcheck.NoError(t, err)
	_, err = workbench.Host().Install(ctx, framehost.InstallationConfig{ID: "additional-validator", Plugin: addition, Enabled: true})
	testcheck.NoError(t, err)
	_, err = workbench.Host().Activate(ctx, framehost.ExportRef{InstallationID: "additional-validator", Release: addition.Revision(), UnitID: "validation", Export: "extra", Contract: point.Ref()})
	testcheck.NoError(t, err)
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
	if err := workbench.Host().Uninstall(ctx, Installation); err != nil {
		t.Fatalf("failed original acquisition retained an unused binding: %v", err)
	}
}

func authorContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func authorFiles(t *testing.T) (Configuration, string, document.DocumentRef) {
	t.Helper()
	config := Configuration{SourceDirectory: t.TempDir(), WorkDirectory: t.TempDir()}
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

func TestWorkbenchCloseKeepsItsOriginalHost(t *testing.T) {
	first, _, _, _, ctx := authorWorkbench(t)
	second, _, _, _, _ := authorWorkbench(t)
	closeFirst := first.Close
	first = second
	testcheck.NoError(t, closeFirst(ctx))
	if _, err := first.Prepare(ctx); err != nil {
		t.Fatalf("closing the first workbench closed the second: %v", err)
	}
}

func authorOwner(t *testing.T) frame.Lifetime {
	t.Helper()
	owner := frame.NewLifetime(context.Background())
	t.Cleanup(func() {
		if _, err := owner.Close(authorContext(t)); err != nil {
			t.Error(err)
		}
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
	prepared, err := workbench.Prepare(ctx)
	testcheck.NoError(t, err)
	view, err := prepared.Acquire(ctx, authorOwner(t), reference)
	testcheck.NoError(t, err)
	report := view.Report()
	if report.Converted.Source != reference || !strings.Contains(report.Converted.HTML, "HELLO &lt;WORLD&gt;") || len(report.Diagnostics) != 1 || report.Diagnostics[0].Rule != "title" {
		t.Fatalf("authored converter/validators did not run: %+v", report)
	}
	binding := view.Binding()
	if len(binding.Roots) != 3 || len(binding.Units) != 3 {
		t.Fatalf("one capture did not retain the converter, two validators and file import: %+v", binding)
	}
	testcheck.ErrorIs(t, workbench.Host().Uninstall(ctx, Installation), framehost.ErrInUse, "live resource did not retain its providers")
	testcheck.NoError(t, view.WithReader(ctx, func(_ context.Context, reader io.Reader) error {
		data, err := io.ReadAll(reader)
		if err == nil && string(data) != report.Converted.HTML {
			return errors.New("resource content differs from conversion")
		}
		return err
	}))
	testcheck.NoError(t, view.Close(ctx))
	testcheck.ErrorIs(t, view.WithReader(ctx, func(context.Context, io.Reader) error { return nil }), frame.ErrClosed, "resource escaped the closed Use")
	assertDirectoryEmpty(t, output)
	if err := workbench.Host().Uninstall(ctx, Installation); err != nil {
		t.Fatalf("closed resource still blocked installation retirement: %v", err)
	}
	testcheck.NoError(t, workbench.Host().WaitRetired(ctx, Installation))
	assertDirectoryEmpty(t, config.WorkDirectory)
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
		if _, err := host.Close(authorContext(t)); err != nil {
			t.Error(err)
		}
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
	root := framehost.ExportRef{InstallationID: Installation, Release: plugin.Revision(), UnitID: "converter", Export: "uppercase", Contract: contracts.Converters.Ref()}
	_, err = host.Activate(ctx, root)
	testcheck.ErrorIs(t, err, fs.ErrNotExist, "missing template did not fail partial setup")
	for _, observed := range host.Observations() {
		if observed.Source.UnitID == "converter" {
			testcheck.NoError(t, host.WaitInstanceRetired(ctx, observed.ID))
		}
	}
	assertDirectoryEmpty(t, config.WorkDirectory)
	snapshot, err := host.Snapshot(ctx, contracts.Converters.Ref())
	testcheck.NoError(t, err)
	candidates, err := framehost.Candidates(snapshot, contracts.Converters)
	if err != nil || len(candidates) != 0 {
		t.Fatalf("partially prepared converter became public: %d candidates, %v", len(candidates), err)
	}
	encoded, err = json.Marshal(config)
	testcheck.NoError(t, err)
	testcheck.NoError(t, host.Replace(ctx, Installation, plugin, encoded))
	testcheck.NoError(t, host.WaitRetired(ctx, Installation))
	if _, err := host.Activate(ctx, root); err != nil {
		t.Fatalf("corrected original configuration did not repair setup: %v", err)
	}
	t.Log("missing template error was located at the authored setup; original workspace was removed before configuration repair and successful reactivation")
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
		unit := framehost.Unit{
			Declaration: framehost.UnitDeclaration{ID: "poll", Profile: framehost.NativeGo},
			Setup: func(_ context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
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
		plugin, err := framehost.Define(framehost.Definition{
			Revision: value.Hash([]byte("authored-polling")),
			Units:    []framehost.Unit{unit},
		})
		testcheck.NoError(t, err)
		host, err := framehost.New(t.Context(), framehost.Config{})
		testcheck.NoError(t, err)
		t.Cleanup(func() {
			if _, err := host.Close(context.Background()); err != nil {
				t.Error(err)
			}
		})
		installed, err := host.Install(t.Context(), framehost.InstallationConfig{
			ID: "poller", Plugin: plugin, Enabled: true,
		})
		testcheck.NoError(t, err)
		scope, err := host.Admission().OpenScope(t.Context(), "polling")
		testcheck.NoError(t, err)
		running, err := host.StartUnit(t.Context(), scope, installed.Unit("poll"))
		testcheck.NoError(t, err)
		callbackContext := <-entered
		if err := frame.ContextError(callbackContext); err != nil {
			t.Fatalf("polling retained the finished preparation context: %v", err)
		}
		time.Sleep(3 * interval)
		if calls.Load() != 1 {
			t.Fatal("polling overlapped its unfinished callback")
		}
		release <- struct{}{}
		synctest.Wait()
		time.Sleep(interval - time.Nanosecond)
		if calls.Load() != 1 {
			t.Fatal("polling delay began before the previous callback finished")
		}
		time.Sleep(time.Nanosecond)
		callbackContext = <-entered

		canceled, cancel := context.WithCancel(t.Context())
		cancel()
		testcheck.ErrorIs(t, running.Stop(canceled), context.Canceled, "unfinished callback did not retain retirement")
		synctest.Wait()
		if frame.ContextError(callbackContext) == nil {
			t.Fatal("original callback did not observe lifetime cancellation")
		}
		copied := running
		stopped := make(chan error, 1)
		go func() { stopped <- copied.Stop(t.Context()) }()
		synctest.Wait()
		select {
		case err := <-stopped:
			t.Fatalf("retirement completed before the callback exited: %v", err)
		default:
		}
		release <- struct{}{}
		testcheck.NoError(t, <-stopped)
		testcheck.ErrorIs(t, <-reported, failure, "polling lost the original business failure")
		if err := running.Stop(t.Context()); err != nil {
			t.Fatalf("original handle did not join the same retirement: %v", err)
		}
		time.Sleep(2 * interval)
		if calls.Load() != 2 {
			t.Fatal("released polling started another callback")
		}
	})
}

func TestUnlinkedViewReleasesItsOriginalFileAndProviders(t *testing.T) {
	workbench, _, output, reference, ctx := authorWorkbench(t)
	prepared, err := workbench.Prepare(ctx)
	testcheck.NoError(t, err)
	view, err := prepared.Acquire(ctx, authorOwner(t), reference)
	testcheck.NoError(t, err)
	testcheck.NoError(t, os.Remove(view.resource.file.Name()))
	if err := view.Close(ctx); err != nil {
		t.Fatalf("already absent path prevented release: %v", err)
	}
	_, err = view.resource.file.Stat()
	testcheck.ErrorIs(t, err, os.ErrClosed, "original file descriptor remained open")
	if err := workbench.Host().Uninstall(ctx, Installation); err != nil {
		t.Fatalf("released file retained its providers: %v", err)
	}
	testcheck.NoError(t, workbench.Host().WaitRetired(ctx, Installation))
	assertDirectoryEmpty(t, output)
}

func TestViewReaderRejectsItsFencedOriginalGrant(t *testing.T) {
	previous := runtime.GOMAXPROCS(1)
	defer runtime.GOMAXPROCS(previous)
	workbench, _, _, reference, ctx := authorWorkbench(t)
	prepared, err := workbench.Prepare(ctx)
	testcheck.NoError(t, err)
	view, err := prepared.Acquire(ctx, authorOwner(t), reference)
	testcheck.NoError(t, err)
	workbench.Host().Admission().FenceScope(workbench.scope.ID())
	called := false
	err = view.WithReader(ctx, func(context.Context, io.Reader) error { called = true; return nil })
	if called || !errors.Is(err, framehost.ErrFenced) && !errors.Is(err, frame.ErrClosed) {
		t.Fatalf("fenced grant reached a new reader: called=%v, %v", called, err)
	}
}

func TestInterruptedAcquisitionClosesItsUndeliveredUse(t *testing.T) {
	cause := errors.New("validator interrupted acquisition")
	workbench, _, output, reference, ctx := authorWorkbench(t)
	point := workbench.Contracts().Validators
	plugin, err := framehost.Define(framehost.Definition{
		Revision: value.Hash([]byte("interrupted-acquisition")),
		Units: []framehost.Unit{{
			Declaration: framehost.UnitDeclaration{ID: "validation", Profile: framehost.NativeGo, Exports: []framehost.ExportDeclaration{{Name: "interrupt", Contract: point.Ref()}}},
			Setup: func(context.Context, framehost.Setup) ([]framehost.ExportValue, error) {
				return []framehost.ExportValue{framehost.Offer("interrupt", point).Value(document.ValidatorMetadata{Name: "interrupt"}, document.Validator(func(context.Context, document.Converted) ([]document.Diagnostic, error) {
					panic(cause)
				}))}, nil
			},
		}},
	})
	testcheck.NoError(t, err)
	_, err = workbench.Host().Install(ctx, framehost.InstallationConfig{ID: "interrupted", Plugin: plugin, Enabled: true})
	testcheck.NoError(t, err)
	root := framehost.ExportRef{InstallationID: "interrupted", Release: plugin.Revision(), UnitID: "validation", Export: "interrupt", Contract: point.Ref()}
	_, err = workbench.Host().Activate(ctx, root)
	testcheck.NoError(t, err)
	prepared, err := workbench.Prepare(ctx)
	testcheck.NoError(t, err)
	owner := authorOwner(t)
	exited := make(chan any, 1)
	go func() {
		defer func() { exited <- recover() }()
		_, _ = prepared.Acquire(ctx, owner, reference)
		t.Error("acquisition swallowed the callback interruption")
	}()
	select {
	case recovered := <-exited:
		if recovered != cause {
			t.Fatalf("acquisition changed the original interruption: %v", recovered)
		}
	case <-ctx.Done():
		t.Fatal(context.Cause(ctx))
	}
	if err := workbench.Host().Uninstall(ctx, Installation); err != nil {
		t.Fatalf("acquisition without a returned View retained its original providers: %v", err)
	}
	if err := workbench.Host().Uninstall(ctx, "interrupted"); err != nil {
		t.Fatalf("acquisition retained its failed validator: %v", err)
	}
	assertDirectoryEmpty(t, output)
}

func TestAuthoredSourceAndValidationPreserveCancellation(t *testing.T) {
	configuration, _, reference := authorFiles(t)
	root, err := os.OpenRoot(configuration.SourceDirectory)
	testcheck.NoError(t, err)
	defer root.Close()
	reader, err := document.NewFileReader(root, maxSourceBytes)
	testcheck.NoError(t, err)
	cause := errors.New("caller stopped the document task")
	for _, deadline := range []bool{false, true} {
		ctx, cancel := context.WithCancelCause(t.Context())
		category := context.Canceled
		if deadline {
			var stop context.CancelFunc
			ctx, stop = context.WithDeadlineCause(t.Context(), time.Now().Add(-time.Second), cause)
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
}
