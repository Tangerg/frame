package managed_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Tangerg/frame/process/runner"
	"github.com/Tangerg/frame/sdk/go"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	"github.com/Tangerg/frame/sdk/go/managed"
	"github.com/Tangerg/frame/sdk/go/process"
	"github.com/Tangerg/frame/sdk/go/value"
	"github.com/Tangerg/frame/sqlite"
)

func echoContract() (*frame.Method, *frame.Capability, error) {
	method, err := frame.NewMethod[string, string](frame.MethodConfig{Name: "document.echo", Kind: frame.Query, Target: "document", Description: "Read the exact document text."})
	if err != nil {
		return nil, nil, err
	}
	contract, err := frame.NewCapability("document.echo", method.Descriptor())
	return method, contract, err
}

const failPreparationEnv = "FRAME_PROCESS_FAIL_PREPARATION"

func TestLocalProcessHelper(t *testing.T) {
	directory := os.Getenv("FRAME_PROCESS_HELPER")
	if directory == "" {
		return
	}
	err := func() error {
		_, contract, err := echoContract()
		if err != nil {
			return err
		}
		return process.ServeStdio(context.Background(), process.Unit{
			ID: "backend", Exports: map[string]*frame.Capability{"echo": contract},
			Prepare: func(ctx context.Context, setup process.Setup) (process.Prepared, error) {
				if err := os.WriteFile(filepath.Join(directory, "prepared"), []byte("once"), 0600); err != nil {
					return process.Prepared{}, err
				}
				if os.Getenv("FRAME_PROCESS_WAIT") == "1" {
					<-ctx.Done()
					return process.Prepared{}, context.Cause(ctx)
				}
				if os.Getenv(failPreparationEnv) == "1" {
					if _, err := setup.Lifetime.Cleanup("staged output", func() error {
						return errors.New("staged output cleanup failed")
					}); err != nil {
						return process.Prepared{}, err
					}
					return process.Prepared{}, errors.New("staged output preparation failed")
				}
				echo := frame.Handler(func(ctx context.Context, invocation frame.Invocation) (value.JSON, error) {
					if _, err := os.Stat(filepath.Join(directory, "activated")); err != nil {
						return value.JSON{}, errors.New("business executed before activation")
					}
					return invocation.Input(), nil
				})
				return process.Prepared{Exports: map[string]frame.Service{"echo": echo},
					Activate: func(context.Context) error {
						return os.WriteFile(filepath.Join(directory, "activated"), []byte("once"), 0600)
					}}, nil
			},
		})

	}()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(0)
}

type source struct {
	program      managed.Program
	programCalls atomic.Int32
}

func programEnvironment() []string {
	if runtime.GOOS == "windows" {
		return []string{"SystemRoot=" + os.Getenv("SystemRoot")}
	}
	return nil
}

func (s *source) Program(context.Context, framehost.UnitBinding) (managed.Program, error) {
	s.programCalls.Add(1)
	return s.program, nil
}

type environment struct {
	ctx       context.Context
	store     sqlite.Store
	runner    *runner.Client
	driver    *managed.Driver
	host      framehost.Host
	source    *source
	ref       framehost.ExportRef
	directory string
}

// Keep the socket path independent of test names and the server available
// until the Host has finished its cleanup calls.
func startTestRunner(t testing.TB) *runner.Client {
	t.Helper()
	directory, err := os.MkdirTemp("", "frame-runner-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(directory); err != nil {
			t.Error(err)
		}
	})
	server, err := runner.Open(runner.Config{Directory: directory})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := server.Close(); err != nil {
			t.Error(err)
		}
	})
	socket := filepath.Join(directory, "socket")
	listener, err := server.Listen(socket)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- server.Serve(ctx, listener) }()
	t.Cleanup(func() {
		cancel()
		_ = listener.Close()
		if err := <-served; !errors.Is(err, context.Canceled) {
			t.Errorf("runner stopped serving before its fixture: %v", err)
		}
	})
	client, err := runner.NewClient(socket)
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func openProcessBackend(t testing.TB, ctx context.Context) (*runner.Client, sqlite.Store) {
	t.Helper()
	client := startTestRunner(t)
	store, err := sqlite.Open(ctx, sqlite.Config{Path: filepath.Join(t.TempDir(), "state.sqlite"), Admission: framehost.NewAdmission()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	return client, store
}

func installTestUnit(t testing.TB, ctx context.Context, host framehost.Host, id framehost.InstallationID, unit framehost.Unit) framehost.UnitRef {
	t.Helper()
	plugin, err := framehost.Define(framehost.Definition{Revision: value.Hash([]byte(id)), Units: []framehost.Unit{unit}})
	if err != nil {
		t.Fatal(err)
	}
	installed, err := host.Install(ctx, framehost.InstallationConfig{ID: id, Plugin: plugin, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	return installed.Unit(unit.Declaration.ID)
}

func newEnvironment(t testing.TB, wait bool) *environment {
	return newConfiguredEnvironment(t, wait, nil, nil)
}

func newConfiguredEnvironment(t testing.TB, wait bool, protocol process.Protocol, closeDiagnostic error) *environment {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	t.Cleanup(cancel)
	directory := t.TempDir()
	client, store := openProcessBackend(t, ctx)
	if err := client.Fence(ctx, store.Epoch()); err != nil {
		t.Fatal(err)
	}
	_, capability, err := echoContract()
	if err != nil {
		t.Fatal(err)
	}
	contract, err := framehost.NewPortableContract[frame.Service]("1", capability)
	if err != nil {
		t.Fatal(err)
	}
	ref := contract.Ref()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(executable)
	if err != nil {
		t.Fatal(err)
	}
	source := &source{program: managed.Program{Command: executable, ExecutableDigest: value.Hash(data), Args: []string{"-test.run=^TestLocalProcessHelper$"}, Env: append(programEnvironment(), "FRAME_PROCESS_HELPER="+directory), Directory: directory}}
	if wait {
		source.program.Env = append(source.program.Env, "FRAME_PROCESS_WAIT=1")
	}
	driver, err := managed.New(managed.Config{Runner: client, Store: store, Source: source, CloseTimeout: 3 * time.Second, MaxFrameBytes: 1 << 20, Protocol: protocol})
	if err != nil {
		t.Fatal(err)
	}
	host, err := framehost.New(ctx, framehost.Config{Authority: store, Drivers: []framehost.Driver{driver}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		closeCtx, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		outcome, err := host.Close(closeCtx)
		if !outcome.Released || err != nil && closeDiagnostic == nil {
			t.Errorf("host release: %+v %v", outcome, err)
		}
		if closeDiagnostic != nil {
			if len(outcome.Failures) == 0 {
				t.Error("original close diagnostic was lost")
			}
			for _, failure := range outcome.Failures {
				if !strings.Contains(failure.Detail, closeDiagnostic.Error()) {
					t.Errorf("unexpected close diagnostic: %+v", failure)
				}
			}
		}
	})
	if err := host.Register(contract); err != nil {
		t.Fatal(err)
	}
	plugin, err := framehost.Define(framehost.Definition{Revision: value.Hash([]byte("echo release")), Units: []framehost.Unit{{Declaration: framehost.UnitDeclaration{ID: "backend", Profile: framehost.LocalProcess, Exports: []framehost.ExportDeclaration{{Name: "echo", Contract: ref}}}}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := host.Install(ctx, framehost.InstallationConfig{ID: "echo", Plugin: plugin, Configuration: []byte(`{}`), Enabled: true}); err != nil {
		t.Fatal(err)
	}
	return &environment{ctx: ctx, store: store, runner: client, driver: driver, host: host, source: source, ref: framehost.ExportRef{InstallationID: "echo", Release: plugin.Revision(), UnitID: "backend", Export: "echo", Contract: ref}, directory: directory}
}

func TestApprovedProcessUsesPublicContractAndReleasesOriginalAttempt(t *testing.T) {
	e := newEnvironment(t, false)
	binding, err := e.host.Plan(e.ctx, e.ref)
	if err != nil {
		t.Fatal(err)
	}
	owner := frame.NewLifetime(e.ctx)
	scope, err := e.host.Admission().OpenScope(e.ctx, "document")
	if err != nil {
		t.Fatal(err)
	}
	use, err := e.host.Acquire(e.ctx, binding, framehost.UseConfig{Owner: owner, Scope: scope})
	if err != nil {
		t.Fatal(err)
	}
	input, err := value.EncodeJSON("document exact text")
	if err != nil {
		t.Fatal(err)
	}
	err = framehost.BorrowExport[frame.Service](e.ctx, use, e.ref, func(ctx context.Context, capability frame.Service) error {
		invocation, err := frame.NewQueryInvocation("document.echo", input)
		if err != nil {
			return err
		}
		result, err := capability.Invoke(ctx, invocation)
		if err == nil && result != input {
			return fmt.Errorf("reply changed: %s", result.String())
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := use.Close(e.ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := owner.Close(e.ctx); err != nil {
		t.Fatal(err)
	}
	if err := e.host.Disable(e.ctx, "echo"); err != nil {
		t.Fatal(err)
	}
	if err := e.host.WaitRetired(e.ctx, "echo"); err != nil {
		t.Fatal(err)
	}
	attempts, err := e.store.Attempts(e.ctx)
	if err != nil || len(attempts) != 1 || !attempts[0].ExitProven() || attempts[0].Proof == nil {
		t.Fatalf("original attempt release: %+v %v", attempts, err)
	}
	observed, err := e.runner.Inspect(e.ctx, managed.RunnerAttempt(attempts[0].Attempt))
	if err != nil || observed.State != runner.Exited || observed.ProofID != attempts[0].Proof.ExitID {
		t.Fatalf("actual runner exit: %+v %v", observed, err)
	}
	if held, err := e.store.ExecutionDependencies(e.ctx); err != nil || len(held) != 0 {
		t.Fatalf("released execution retained dependencies: %+v %v", held, err)
	}
	if e.source.programCalls.Load() != 1 {
		t.Fatal("acquiring the original binding created a second process")
	}
}

func TestManagedCloseReportsCleanupAfterFailedPreparation(t *testing.T) {
	e := newConfiguredEnvironment(t, false, nil, errors.New("outcome_unknown"))
	e.source.program.Env = append(e.source.program.Env, failPreparationEnv+"=1")
	if _, err := e.host.Activate(e.ctx, e.ref); !errors.Is(err, frame.ErrOutcomeUnknown) {
		t.Fatalf("failed preparation: %v", err)
	}
	if err := e.host.WaitRetired(e.ctx, "echo"); err != nil {
		t.Fatal(err)
	}
	attempts, err := e.store.Attempts(e.ctx)
	if err != nil || len(attempts) != 1 || !attempts[0].ExitProven() {
		t.Fatalf("original child exit: %+v %v", attempts, err)
	}
}

func TestManagedChildExitRetiresItsOriginalHostInstance(t *testing.T) {
	e := newEnvironment(t, false)
	if _, err := e.host.Activate(e.ctx, e.ref); err != nil {
		t.Fatal(err)
	}
	attempt := originalAttempt(t, e)
	exited, err := e.runner.CloseAttempt(e.ctx, attempt)
	if err != nil || exited.State != runner.Exited {
		t.Fatalf("original child did not exit: %+v %v", exited, err)
	}

	wait, cancel := context.WithTimeout(e.ctx, 3*time.Second)
	defer cancel()
	if err := e.host.WaitRetired(wait, e.ref.InstallationID); err != nil {
		t.Fatalf("child exited while its original Host instance stayed current: %v", err)
	}
	record, err := e.store.Attempt(e.ctx, attempt.AttemptID)
	if err != nil || record.State() != framehost.AttemptReleased || !record.ExitProven() || record.Proof.ExitID != exited.ProofID {
		t.Fatalf("retirement lost the original exit: %+v %v", record, err)
	}
	if _, err := e.host.Activate(e.ctx, e.ref); err != nil || e.source.programCalls.Load() != 2 {
		t.Fatalf("original retirement prevented a fresh execution: creations=%d %v", e.source.programCalls.Load(), err)
	}
}

func TestDisableDuringRealProcessSetupCannotPublishOrActivate(t *testing.T) {
	e := newEnvironment(t, true)
	result := make(chan error, 1)
	go func() { _, err := e.host.Activate(e.ctx, e.ref); result <- err }()
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	waiting := true
	for waiting {
		select {
		case <-e.ctx.Done():
			t.Fatal(context.Cause(e.ctx))
		case err := <-result:
			t.Fatalf("setup did not remain preparing: %v", err)
		case <-ticker.C:
			_, err := os.Stat(filepath.Join(e.directory, "prepared"))
			waiting = errors.Is(err, os.ErrNotExist)
			if err != nil && !waiting {
				t.Fatal(err)
			}
		}
	}
	if err := e.host.Disable(e.ctx, "echo"); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-result:
		if err == nil {
			t.Fatal("withdrawn preparation published")
		}
	case <-e.ctx.Done():
		t.Fatal(context.Cause(e.ctx))
	}
	if err := e.host.WaitRetired(e.ctx, "echo"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(e.directory, "activated")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("withdrawn setup activated: %v", err)
	}
	attempts, err := e.store.Attempts(e.ctx)
	if err != nil || len(attempts) != 1 || !attempts[0].ExitProven() {
		t.Fatalf("late preparation lost protection: %+v %v", attempts, err)
	}
}

type sourceCaptureProtocol struct {
	cleanupProtocol
	reuse    func()
	metadata process.ExportMetadata
}

func (p *sourceCaptureProtocol) Prepare(setup framehost.Setup, metadata process.ExportMetadata, maximum int) (process.Connection, error) {
	p.reuse()
	p.metadata = metadata
	return p.cleanupProtocol.Prepare(setup, metadata, maximum)
}

func TestProcessCapturesSelectionBeforeCallingAnotherOwner(t *testing.T) {
	protocol := &sourceCaptureProtocol{cleanupProtocol: cleanupProtocol{connection: &cleanupConnection{}}}
	e := newConfiguredEnvironment(t, false, protocol, nil)
	original, err := value.EncodeJSON("original metadata")
	if err != nil {
		t.Fatal(err)
	}
	e.source.program.Metadata = process.ExportMetadata{"selection": original}
	protocol.reuse = func() {
		e.source.program.Args[0] = "reused\x00argument"
		e.source.program.Env[0] = "reused\x00environment"
		delete(e.source.program.Metadata, "selection")
	}
	if _, err := e.host.Activate(e.ctx, e.ref); err != nil {
		t.Errorf("source reuse changed the selected command: %v", err)
	}
	if protocol.metadata["selection"] != original {
		t.Error("source reuse changed the selected metadata")
	}
}
