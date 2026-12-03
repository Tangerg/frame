package editor

import (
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

	"github.com/Tangerg/frame"
	framehost "github.com/Tangerg/frame/host"
	"github.com/Tangerg/frame/process"
	"github.com/Tangerg/frame/process/runner"
	"github.com/Tangerg/frame/sqlite"
	"github.com/Tangerg/frame/value"
)

const (
	installedRunnerVariable = "FRAME_INSTALLED_RUNNER"
	originalHostVariable    = "FRAME_INSTALLED_GO_ORIGINAL_HOST"
	workerStartedVariable   = "FRAME_INSTALLED_GO_WORKER_STARTED"
	managedMethod           = "editor.read"
	managedInstallation     = "editor"
	managedUnit             = "reader"
	managedExport           = "read"
	waitForCancellation     = "wait for cancellation"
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
	if replacement.ID == original.ID {
		t.Fatal("runner restart retained the original live identity")
	}
	application := openManagedHost(t, ctx, directory, reopened)
	pending, err := application.store.PendingAttempts(ctx)
	if err != nil || len(pending) != 1 || pending[0].State() != framehost.AttemptHandoff || pending[0].Proof == nil {
		t.Fatalf("missing original exit handoff: %+v, %v", pending, err)
	}
	saved := pending[0]
	observed, err := reopened.Inspect(ctx, process.RunnerAttempt(saved.Attempt))
	if err != nil || observed.State != runner.Exited || observed.RunnerID != original.ID || observed.ProofID != saved.Proof.ExitID {
		t.Fatalf("reopened runner lost the original actual exit: %+v, %v", observed, err)
	}
	receipt, err := observed.ExitReceipt()
	if err != nil {
		t.Fatal(err)
	}
	var recorded runner.ExitReceipt
	if err := value.DecodeValue(saved.Proof.Evidence, &recorded, "stored exit"); err != nil || recorded != receipt {
		t.Fatalf("Host and runner disagree on the original receipt: %+v, %+v, %v", recorded, receipt, err)
	}
	if err := application.driver.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	if err := application.host.Restore(ctx, []*framehost.Plugin{application.plugin}); err != nil {
		t.Fatal(err)
	}
	records, err := application.store.Attempts(ctx)
	if err != nil || len(records) != 1 || records[0].State() != framehost.AttemptReleased ||
		records[0].Attempt.ID != saved.Attempt.ID || records[0].Proof == nil || records[0].Proof.ExitID != receipt.ProofID {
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

func startInstalledRunner(t *testing.T, ctx context.Context, binary, directory string) (*runner.Client, runner.Identity, func()) {
	t.Helper()
	endpoint := runnerEndpoint(directory)
	client, err := runner.NewClient(endpoint)
	if err != nil {
		t.Fatal(err)
	}
	command := exec.Command(binary, "-"+runner.DirectoryFlag, runnerDirectory(directory), "-"+runner.SocketFlag, endpoint)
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
	driver *process.Driver
	plugin *framehost.Plugin
	source framehost.ExportRef
}

type approvedProgram process.Program

func (program approvedProgram) Program(context.Context, framehost.UnitBinding) (process.Program, error) {
	return process.Program(program), nil
}

func openManagedHost(t *testing.T, ctx context.Context, directory string, authority process.Runner) managedHost {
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
	executable := testExecutable(t)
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
	driver, err := process.New(process.Config{Runner: authority, Store: store, Source: program, CloseTimeout: 5 * time.Second, MaxFrameBytes: 64 << 10})
	if err != nil {
		t.Fatal(err)
	}
	h, err := framehost.New(ctx, framehost.Config{Authority: store, Drivers: []framehost.Driver{driver}})
	if err != nil {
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

type lostExitAcknowledgement struct {
	*runner.Client
	committed chan runner.ExitReceipt
}

func (r lostExitAcknowledgement) AcknowledgeExit(ctx context.Context, receipt runner.ExitReceipt) error {
	if err := r.Client.AcknowledgeExit(ctx, receipt); err != nil {
		return err
	}
	r.committed <- receipt
	return runner.ErrUnavailable
}

func exerciseOriginalHost(t *testing.T, ctx context.Context, directory string) {
	t.Helper()
	client, err := runner.NewClient(runnerEndpoint(directory))
	if err != nil {
		t.Fatal(err)
	}
	authority := lostExitAcknowledgement{Client: client, committed: make(chan runner.ExitReceipt, 1)}
	app := openManagedHost(t, ctx, directory, authority)
	if err := client.Fence(ctx, app.store.Epoch()); err != nil {
		t.Fatal(err)
	}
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
	if busy, err := client.Inspect(ctx, process.RunnerAttempt(attempt)); err != nil || busy.State != runner.Running {
		t.Fatalf("query cancellation hid the live child: %+v, %v", busy, err)
	}
	if err := app.host.Disable(ctx, managedInstallation); err != nil {
		t.Fatal(err)
	}
	select {
	case receipt := <-authority.committed:
		if receipt.State != runner.Exited || receipt.AttemptID != attempt.ID || receipt.RunnerID != attempt.Realm {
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

func managedCapability(t *testing.T) *frame.Capability {
	t.Helper()
	method, err := frame.NewMethod[string, string](frame.MethodConfig{Name: managedMethod, Kind: frame.Query, Target: managedInstallation, Description: "Read exact editor text."})
	if err != nil {
		t.Fatal(err)
	}
	capability, err := frame.NewCapability(managedMethod, method.Descriptor())
	if err != nil {
		t.Fatal(err)
	}
	return capability
}

func TestInstalledManagedGoWorker(t *testing.T) {
	started := os.Getenv(workerStartedVariable)
	if started == "" {
		return
	}
	waiting, err := value.EncodeJSON(waitForCancellation)
	if err != nil {
		t.Fatal(err)
	}
	err = process.ServeStdio(context.Background(), process.Unit{
		ID: managedUnit, Exports: map[string]*frame.Capability{managedExport: managedCapability(t)},
		Prepare: func(context.Context, process.Setup) (process.Prepared, error) {
			read := frame.Handler(func(ctx context.Context, invocation frame.Invocation) (value.JSON, error) {
				if invocation.Input() != waiting {
					return invocation.Input(), nil
				}
				if err := os.WriteFile(started, nil, 0600); err != nil {
					return value.JSON{}, err
				}
				<-ctx.Done()
				return value.JSON{}, frame.ContextError(ctx)
			})
			return process.Prepared{Exports: map[string]frame.Service{managedExport: read}}, nil
		},
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(0)
}
