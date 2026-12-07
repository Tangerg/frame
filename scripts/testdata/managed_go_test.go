package editor

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/Tangerg/frame/sdk/go"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	"github.com/Tangerg/frame/sdk/go/managed"
	"github.com/Tangerg/frame/sdk/go/sqlite"
	"github.com/Tangerg/frame/sdk/go/value"
)

const (
	installedRunnerVariable = "FRAME_INSTALLED_RUNNER"
	originalHostVariable    = "FRAME_INSTALLED_GO_ORIGINAL_HOST"
)

func TestInstalledManagedGo(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	if directory := os.Getenv(originalHostVariable); directory != "" {
		exerciseOriginalHost(t, ctx, directory)
		return
	}
	binary := os.Getenv(installedRunnerVariable)
	if binary == "" {
		t.Fatal("install frame-runner and set " + installedRunnerVariable)
	}
	directory, err := os.MkdirTemp("", "frame-installed-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(directory); err != nil {
			t.Error(err)
		}
	})
	_, original, stopOriginal := startInstalledRunner(t, ctx, binary, directory)
	child := exec.CommandContext(ctx, testExecutable(t), "-test.run=^TestInstalledManagedGo$", "-test.v")
	child.Env = append(os.Environ(), originalHostVariable+"="+directory)
	if output, err := child.CombinedOutput(); err != nil {
		t.Fatalf("original independent Host: %v\n%s", err, output)
	} else {
		t.Logf("original independent Host exercised the installed runner\n%s", output)
	}
	// The original runner has joined the worker and committed its exit receipt.
	stopOriginal()

	reopened, replacement, _ := startInstalledRunner(t, ctx, binary, directory)
	if replacement == original {
		t.Fatal("runner restart retained the original live identity")
	}
	application := openManagedHost(t, ctx, directory, reopened, nil)
	pending, err := application.store.PendingAttempts(ctx)
	if err != nil || len(pending) != 1 || pending[0].State() != framehost.AttemptHandoff || pending[0].Proof == nil {
		t.Fatalf("missing original exit handoff: %+v, %v", pending, err)
	}
	saved := pending[0]
	observed, err := reopened.Observe(ctx, saved.Attempt)
	if err != nil || observed.State != managed.ProcessExited || observed.Exit == nil || observed.Exit.Realm != original || observed.Exit.ExitID != saved.Proof.ExitID {
		t.Fatalf("reopened runner lost the original actual exit: %+v, %v", observed, err)
	}
	if !bytes.Equal(saved.Proof.Evidence, observed.Exit.Evidence) {
		t.Fatalf("Host and runner disagree on the original receipt: %s, %s", saved.Proof.Evidence, observed.Exit.Evidence)
	}
	if err := application.driver.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	if err := application.host.Restore(ctx, []*framehost.Plugin{application.plugin}); err != nil {
		t.Fatal(err)
	}
	records, err := application.store.Attempts(ctx)
	if err != nil || len(records) != 1 || records[0].State() != framehost.AttemptReleased ||
		records[0].Attempt.ID != saved.Attempt.ID || records[0].Proof == nil || records[0].Proof.ExitID != saved.Proof.ExitID {
		t.Fatalf("recovery changed or failed to settle the original attempt: %+v, %v", records, err)
	}
	if dependencies, err := application.store.ExecutionDependencies(ctx); err != nil || len(dependencies) != 0 {
		t.Fatalf("settled exit retained execution protection: %+v, %v", dependencies, err)
	}
	if outcome, err := application.host.Close(ctx); err != nil || !outcome.Released {
		t.Fatalf("reconstructed Host did not release: %+v, %v", outcome, err)
	}
}

func runnerDirectory(directory string) string { return filepath.Join(directory, "runner") }

func runnerEndpoint(directory string) string {
	return filepath.Join(runnerDirectory(directory), "control")
}

func startInstalledRunner(t *testing.T, ctx context.Context, binary, directory string) (*managed.Supervisor, string, func()) {
	t.Helper()
	endpoint := runnerEndpoint(directory)
	client, err := managed.DialSupervisor(endpoint)
	if err != nil {
		t.Fatal(err)
	}
	command := exec.Command(binary, "-directory", runnerDirectory(directory), "-socket", endpoint)
	command.Stderr = t.Output()
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})
	var waitErr error
	go func() {
		waitErr = command.Wait()
		close(exited)
	}()
	stop := sync.OnceFunc(func() {
		if err := command.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
			t.Errorf("stop installed runner: %v", err)
		}
		<-exited
	})
	t.Cleanup(stop)
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		ready, cancel := context.WithTimeout(ctx, time.Second)
		identity, err := client.Identity(ready)
		cancel()
		if err == nil {
			return client, identity, stop
		}
		select {
		case <-exited:
			t.Fatalf("installed runner exited before admission: %v", waitErr)
		case <-ctx.Done():
			t.Fatalf("installed runner did not listen: %v: %v", ctx.Err(), err)
		case <-ticker.C:
		}
	}
}

type managedHost struct {
	host   framehost.Host
	store  sqlite.Store
	driver *managed.Driver
	plugin *framehost.Plugin
	source framehost.ExportRef
}

type approvedProgram managed.Program

func (program approvedProgram) Program(context.Context, framehost.UnitBinding) (managed.Program, error) {
	return managed.Program(program), nil
}

func openManagedHost(t *testing.T, ctx context.Context, directory string, supervisor *managed.Supervisor, interrupted chan framehost.ExitProof) managedHost {
	t.Helper()
	store, err := sqlite.Open(ctx, sqlite.Config{Path: filepath.Join(directory, "host.sqlite"), Admission: framehost.NewAdmission()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	executable := os.Getenv("FRAME_INSTALLED_GO_WORKER")
	data, err := os.ReadFile(executable)
	if err != nil {
		t.Fatal(err)
	}
	environment := []string{workerStartedVariable + "=" + workerStartedPath(directory)}
	if runtime.GOOS == "windows" {
		environment = append(environment, "SystemRoot="+os.Getenv("SystemRoot"))
	}
	program := approvedProgram{Command: executable, ExecutableDigest: value.Hash(data), Directory: directory, Env: environment,
		Args: []string{"-test.run=^TestInstalledManagedGoWorker$"}}
	var authority framehost.Authority = store
	if interrupted != nil {
		authority = &interruptedHandoff{Store: store, committed: interrupted}
	}
	h, err := framehost.New(ctx, framehost.Config{Authority: authority})
	if err != nil {
		t.Fatal(err)
	}
	driver, err := managed.New(managed.Config{Supervisor: supervisor, Host: h, Source: program, CloseTimeout: 5 * time.Second, MaxFrameBytes: 64 << 10})
	if err != nil {
		t.Fatal(err)
	}
	if err := h.RegisterDriver(driver); err != nil {
		t.Fatal(err)
	}
	contract, err := framehost.NewPortableContract[frame.Service]("1", managedCapability(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := h.Register(contract); err != nil {
		t.Fatal(err)
	}
	plugin, err := framehost.Define(framehost.Definition{Revision: program.ExecutableDigest, Units: []framehost.Unit{{Declaration: framehost.UnitDeclaration{
		ID: managedUnit, Profile: framehost.LocalProcess, Exports: []framehost.ExportDeclaration{{Name: managedExport, Contract: contract.Ref()}},
	}}}})
	if err != nil {
		t.Fatal(err)
	}
	source := framehost.UnitRef{ReleaseRef: framehost.ReleaseRef{InstallationID: managedInstallation, Release: plugin.Revision()}, UnitID: managedUnit}
	return managedHost{host: h, store: store, driver: driver, plugin: plugin, source: source.Export(managedExport, contract.Ref())}
}

// ReleaseAttempt follows acknowledgement by the real runner. Interrupting this
// write leaves an actual receipt for the successor Host to recover.
type interruptedHandoff struct {
	sqlite.Store
	committed chan framehost.ExitProof
}

func (s *interruptedHandoff) BindHost() (framehost.Admission, framehost.Durable) {
	return s.Admission(), s
}

func (s *interruptedHandoff) ReleaseAttempt(ctx context.Context, proof framehost.ExitProof) error {
	select {
	case s.committed <- proof:
	case <-ctx.Done():
		return ctx.Err()
	}
	return framehost.ErrUnavailable
}

func exerciseOriginalHost(t *testing.T, ctx context.Context, directory string) {
	t.Helper()
	client, err := managed.DialSupervisor(runnerEndpoint(directory))
	if err != nil {
		t.Fatal(err)
	}
	committed := make(chan framehost.ExitProof, 1)
	app := openManagedHost(t, ctx, directory, client, committed)
	if _, err := app.host.Install(ctx, framehost.InstallationConfig{ID: managedInstallation, Plugin: app.plugin, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	scope, err := app.host.Admission().OpenScope(ctx, managedInstallation)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := app.host.Plan(ctx, app.source)
	if err != nil {
		t.Fatal(err)
	}
	err = app.host.WithUse(ctx, scope, plan, func(use framehost.Use) error {
		if err := invokeManagedRead(ctx, use, app.source, "installed program"); err != nil {
			return err
		}
		query, cancel := context.WithCancel(ctx)
		defer cancel()
		returned := make(chan error, 1)
		go func() { returned <- invokeManagedRead(query, use, app.source, waitForCancellation) }()
		waitForWorker(t, ctx, workerStartedPath(directory), returned)
		cancel()
		select {
		case err := <-returned:
			if !errors.Is(err, context.Canceled) {
				return fmt.Errorf("canceling a dispatched query: %v", err)
			}
		case <-ctx.Done():
			return ctx.Err()
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	attempts, err := app.store.PendingAttempts(ctx)
	if err != nil || len(attempts) != 1 || attempts[0].State() != framehost.AttemptApproved {
		t.Fatalf("query cancellation advanced execution exit: %+v, %v", attempts, err)
	}
	attempt := attempts[0].Attempt
	if busy, err := client.Observe(ctx, attempt); err != nil || busy.State != managed.ProcessRunning || busy.Exit != nil {
		t.Fatalf("query cancellation hid the live child: %+v, %v", busy, err)
	}
	if err := app.host.Disable(ctx, managedInstallation); err != nil {
		t.Fatal(err)
	}
	select {
	case receipt := <-committed:
		if !receipt.Proves(attempt.ID, attempt.Realm) {
			t.Fatalf("original child did not produce the exit receipt: %+v", receipt)
		}
	case <-ctx.Done():
		t.Fatal("the original runner did not commit its exit acknowledgement")
	}
	// Leaving the Host process here interrupts confirmation after the runner
	// accepted the actual exit. Its successor must finish the same handoff.
}

func invokeManagedRead(ctx context.Context, use framehost.Use, source framehost.ExportRef, text string) error {
	input, err := value.EncodeJSON(text)
	if err != nil {
		return err
	}
	invocation, err := frame.NewQueryInvocation(managedMethod, input)
	if err != nil {
		return err
	}
	return framehost.BorrowExport(ctx, use, source, func(ctx context.Context, read frame.Service) error {
		got, err := read.Invoke(ctx, invocation)
		if err == nil && got != input {
			return fmt.Errorf("unexpected installed process result: %s", got.String())
		}
		return err
	})
}

func waitForWorker(t *testing.T, ctx context.Context, marker string, returned <-chan error) {
	t.Helper()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		if _, err := os.Stat(marker); err == nil {
			return
		} else if !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		select {
		case err := <-returned:
			t.Fatalf("query returned before the worker accepted it: %v", err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-ticker.C:
		}
	}
}

func workerStartedPath(directory string) string { return filepath.Join(directory, "dispatched") }

func testExecutable(t *testing.T) string {
	t.Helper()
	path, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return path
}
