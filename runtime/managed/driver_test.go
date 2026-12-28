package managed_test

import (
	"context"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Tangerg/frame/internal/runner"
	"github.com/Tangerg/frame/internal/testcheck"
	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/runtime/managed"
	"github.com/Tangerg/frame/runtime/sqlite"
	"github.com/Tangerg/frame/runtime/transport"
	"github.com/Tangerg/frame/sdk/go"
	"github.com/Tangerg/frame/sdk/go/process"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

const echoMember = "document.echo"

func exportRoots(roots ...frame.ExportRef) framehost.PlanRequest {
	return framehost.PlanRequest{Roots: roots}
}

func unitRoot(root frame.UnitRef) framehost.PlanRequest {
	return framehost.PlanRequest{UnitRoots: []frame.UnitRef{root}}
}

func activate(ctx context.Context, host framehost.Host, request framehost.PlanRequest) (framehost.BindingPlan, error) {
	plan, err := host.Plan(ctx, request)
	if err != nil {
		return framehost.BindingPlan{}, err
	}
	return host.Activate(ctx, plan)
}

func start(ctx context.Context, host framehost.Host, grant framehost.ScopeGrant, root frame.UnitRef) (framehost.RunningUnit, error) {
	plan, err := host.Plan(ctx, unitRoot(root))
	if err != nil {
		return framehost.RunningUnit{}, err
	}
	return host.Start(ctx, grant, plan)
}

func echoContract() (frame.Capability, error) {
	method, err := frame.NewMethod[string, string](frame.MethodConfig{Name: echoMember, Kind: frame.Query, Target: "document", Description: "Read the exact document text."})
	if err != nil {
		return frame.Capability{}, err
	}
	return frame.NewCapability("document.echo", method)
}

const failPreparationEnv = "FRAME_PROCESS_FAIL_PREPARATION"

func TestLocalProcessHelper(t *testing.T) {
	directory := os.Getenv("FRAME_PROCESS_HELPER")
	if directory == "" {
		return
	}
	err := func() error {
		contract, err := echoContract()
		if err != nil {
			return err
		}
		return process.ServeStdio(context.Background(), process.Unit{
			ID: "backend", Exports: map[string]frame.Capability{"echo": contract},
			Prepare: func(ctx context.Context, setup process.Setup) (process.Prepared, error) {
				if err := os.WriteFile(filepath.Join(directory, "prepared"), []byte("once"), 0o600); err != nil {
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
				method, _ := contract.Method(echoMember)
				echo, err := frame.Implement(contract, method.Handle(func(ctx context.Context, invocation frame.Invocation) (framevalue.JSON, error) {
					if _, err := os.Stat(filepath.Join(directory, "activated")); err != nil {
						return framevalue.JSON{}, errors.New("business executed before activation")
					}
					return invocation.Input(), nil
				}))
				if err != nil {
					return process.Prepared{}, err
				}
				return process.Prepared{Exports: map[string]frame.Service{"echo": echo},
					Activate: func(context.Context) error {
						return os.WriteFile(filepath.Join(directory, "activated"), []byte("once"), 0o600)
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
	ref       frame.ExportRef
	directory string
	stderr    *os.File
}

func startTestRunner(t testing.TB, stderr *os.File) *runner.Client {
	t.Helper()
	supervisor, err := managed.OpenLocal(stderr)
	testcheck.NoError(t, err)
	t.Cleanup(func() { testcheck.Check(t, supervisor.Close(context.Background())) })
	return managed.ControlOfTestSupervisor(supervisor).(*runner.Client)
}

func localSupervisorFixture(t *testing.T) (*managed.Supervisor, string, context.Context) {
	t.Helper()
	var parent string
	if runtime.GOOS == "windows" {
		parent = t.TempDir()
		t.Setenv("TMP", parent)
		t.Setenv("TEMP", parent)
	} else {
		// A Unix socket path must be short. t.TempDir would contain the name
		// of the test.
		var err error
		parent, err = os.MkdirTemp("/tmp", "frame-test-")
		testcheck.NoError(t, err)
		t.Cleanup(func() { testcheck.Check(t, os.RemoveAll(parent)) })
		t.Setenv("TMPDIR", parent)
	}
	supervisor, err := managed.OpenLocal(nil)
	testcheck.NoError(t, err)
	t.Cleanup(func() { testcheck.Check(t, supervisor.Close(context.Background())) })
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	t.Cleanup(cancel)
	_, err = supervisor.Identity(ctx)
	testcheck.NoError(t, err)
	entries, err := os.ReadDir(parent)
	testcheck.NoError(t, err)
	if len(entries) != 1 {
		t.Fatalf("ReadDir(%s) = %v, want one temporary journal", parent, entries)
	}
	return supervisor, filepath.Join(parent, entries[0].Name()), ctx
}

func TestLocalSupervisorRetiresTemporaryJournalAfterCanceledClose(t *testing.T) {
	supervisor, journal, ctx := localSupervisorFixture(t)
	abandoned, abandon := context.WithCancel(t.Context())
	abandon()
	workers := runtime.GOMAXPROCS(1)
	err := supervisor.Close(abandoned)
	runtime.GOMAXPROCS(workers)
	if err != nil {
		testcheck.ErrorIs(t, err, context.Canceled, "interrupted local supervisor observation")
	}
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	for {
		_, err := os.Stat(journal)
		if errors.Is(err, os.ErrNotExist) {
			break
		}
		testcheck.NoError(t, err)
		testcheck.Await(ctx, t, tick.C, "first close must remove the temporary journal without another close")
	}
	testcheck.NoError(t, supervisor.Close(ctx))
}

func TestLocalSupervisorLeavesReplacementDirectoryIntact(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows prevents renaming the open directory")
	}
	supervisor, journal, ctx := localSupervisorFixture(t)
	original := journal + "-original"
	testcheck.NoError(t, os.Rename(journal, original))
	restore := sync.OnceFunc(func() {
		testcheck.Check(t, os.RemoveAll(journal))
		testcheck.Check(t, os.Rename(original, journal))
	})
	t.Cleanup(restore)
	testcheck.NoError(t, os.Mkdir(journal, 0o700))
	sentinel := filepath.Join(journal, "successor")
	testcheck.NoError(t, os.WriteFile(sentinel, []byte("new owner"), 0o600))
	closeErr := supervisor.Close(ctx)
	contents, err := os.ReadFile(sentinel)
	testcheck.NoError(t, err)
	testcheck.Equal(t, string(contents), "new owner", "replacement directory was changed")
	testcheck.Error(t, closeErr, "original temporary journal was not released")
	restore()
	testcheck.NoError(t, supervisor.Close(ctx))
	_, err = os.Stat(journal)
	testcheck.ErrorIs(t, err, os.ErrNotExist, "retry must release the original temporary journal")
}

func openProcessBackend(ctx context.Context, t testing.TB, stderr *os.File) (*runner.Client, sqlite.Store) {
	t.Helper()
	client := startTestRunner(t, stderr)
	store, err := sqlite.Open(ctx, sqlite.Config{Path: filepath.Join(t.TempDir(), "state.sqlite"), Admission: framehost.NewAdmission()})
	testcheck.NoError(t, err)
	t.Cleanup(func() { testcheck.Check(t, store.Close()) })
	return client, store
}

func installTestUnit(ctx context.Context, t testing.TB, host framehost.Host, id frame.InstallationID, unit frame.Unit) frame.UnitRef {
	t.Helper()
	plugin, err := frame.Define(frame.Definition{Revision: framevalue.Hash([]byte(id)), Units: []frame.Unit{unit}})
	testcheck.NoError(t, err)
	installed, err := host.Install(ctx, framehost.InstallationConfig{ID: id, Plugin: plugin, Enabled: true})
	testcheck.NoError(t, err)
	return installed.Unit(unit.Declaration.ID)
}

func newEnvironment(t testing.TB, wait bool) *environment {
	return newConfiguredEnvironment(t, wait, nil, nil)
}

func newConfiguredEnvironment(t testing.TB, wait bool, protocol transport.Protocol, closeDiagnostic error) *environment {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	t.Cleanup(cancel)
	directory := t.TempDir()
	stderr, err := os.Create(filepath.Join(t.TempDir(), "stderr"))
	testcheck.NoError(t, err)
	t.Cleanup(func() { testcheck.Check(t, stderr.Close()) })
	client, store := openProcessBackend(ctx, t, stderr)
	testcheck.NoError(t, client.Fence(ctx, store.Epoch()))
	capability, err := echoContract()
	testcheck.NoError(t, err)
	contract, err := frame.NewPortableContract[frame.Service]("1", capability)
	testcheck.NoError(t, err)
	ref := contract.Ref()
	executable, err := os.Executable()
	testcheck.NoError(t, err)
	data, err := os.ReadFile(executable)
	testcheck.NoError(t, err)
	source := &source{program: managed.Program{Command: executable, ExecutableDigest: framevalue.Hash(data), Args: []string{"-test.run=^TestLocalProcessHelper$"}, Env: append(programEnvironment(), "FRAME_PROCESS_HELPER="+directory), Directory: directory}}
	if wait {
		source.program.Env = append(source.program.Env, "FRAME_PROCESS_WAIT=1")
	}
	host, err := framehost.New(ctx, framehost.Config{Authority: store})
	testcheck.NoError(t, err)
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
	driver, err := managed.New(managed.Config{Supervisor: managed.SupervisorForTest(client), Host: host, Source: source, CloseTimeout: time.Second, MaxFrameBytes: 1 << 20, Protocol: protocol})
	testcheck.NoError(t, err)
	testcheck.NoError(t, host.RegisterDriver(driver))
	testcheck.NoError(t, host.Register(contract))
	plugin, err := frame.Define(frame.Definition{Revision: framevalue.Hash([]byte("echo release")), Units: []frame.Unit{{Declaration: frame.UnitDeclaration{ID: "backend", Profile: frame.LocalProcess, Exports: []frame.ExportDeclaration{{Name: "echo", Contract: ref}}}}}})
	testcheck.NoError(t, err)
	_, err = host.Install(ctx, framehost.InstallationConfig{ID: "echo", Plugin: plugin, Configuration: []byte(`{}`), Enabled: true})
	testcheck.NoError(t, err)
	return &environment{ctx: ctx, store: store, runner: client, driver: driver, host: host, source: source, ref: frame.ExportRef{InstallationID: "echo", Release: plugin.Revision(), UnitID: "backend", Export: "echo", Contract: ref}, directory: directory, stderr: stderr}
}

func storedExit(t testing.TB, record framehost.AttemptRecord) runner.ExitReceipt {
	t.Helper()
	if !record.ExitProven() {
		t.Fatalf("attempt has no proven exit: %+v", record)
	}
	var receipt runner.ExitReceipt
	testcheck.NoError(t, json.Unmarshal(record.Proof.Evidence, &receipt, json.RejectUnknownMembers(true)))
	return receipt
}

func TestApprovedProcessUsesPublicContractAndReleasesOriginalAttempt(t *testing.T) {
	e := newEnvironment(t, false)
	binding, err := e.host.Plan(e.ctx, exportRoots(e.ref))
	testcheck.NoError(t, err)
	owner := frame.NewLifetime(e.ctx)
	scope, err := e.host.Admission().OpenScope(e.ctx, "document")
	testcheck.NoError(t, err)
	use, err := e.host.Acquire(e.ctx, binding, framehost.UseConfig{Owner: owner, Scope: scope})
	testcheck.NoError(t, err)
	input, err := framevalue.EncodeJSON("document exact text")
	testcheck.NoError(t, err)
	err = framehost.BorrowExport[frame.Service](e.ctx, use, e.ref, func(ctx context.Context, capability frame.Service) error {
		invocation, err := frame.NewQueryInvocation(echoMember, input)
		if err != nil {
			return err
		}
		result, err := capability.Invoke(ctx, invocation)
		if err == nil && result != input {
			return fmt.Errorf("reply changed: %s", result.String())
		}
		return err
	})
	testcheck.NoError(t, err)
	_, err = use.Close(e.ctx)
	testcheck.NoError(t, err)
	_, err = owner.Close(e.ctx)
	testcheck.NoError(t, err)
	testcheck.NoError(t, e.host.Disable(e.ctx, "echo", nil))
	testcheck.NoError(t, e.host.WaitRetired(e.ctx, "echo"))
	attempts, err := e.store.Attempts(e.ctx)
	if err != nil || len(attempts) != 1 || !attempts[0].ExitProven() {
		t.Fatalf("original attempt release: %+v %v", attempts, err)
	}
	observed, err := managed.SupervisorForTest(e.runner).Observe(e.ctx, attempts[0].Attempt)
	if err != nil || observed.State != managed.ProcessExited || observed.Reason == "" || !reflect.DeepEqual(observed.Exit, attempts[0].Proof) {
		t.Fatalf("actual process exit: %+v %v", observed, err)
	}
	if held, err := e.store.ExecutionDependencies(e.ctx); err != nil || len(held) != 0 {
		t.Fatalf("released execution retained dependencies: %+v %v", held, err)
	}
	testcheck.Equal(t, e.source.programCalls.Load(), 1, "acquiring the original binding created a second process")
}

func TestManagedCloseReportsCleanupAfterFailedPreparation(t *testing.T) {
	e := newConfiguredEnvironment(t, false, nil, errors.New("outcome_unknown"))
	e.source.program.Env = append(e.source.program.Env, failPreparationEnv+"=1")
	_, err := activate(e.ctx, e.host, exportRoots(e.ref))
	testcheck.ErrorIs(t, err, frame.ErrOutcomeUnknown, "failed preparation")
	testcheck.NoError(t, e.host.WaitRetired(e.ctx, "echo"))
	attempts, err := e.store.Attempts(e.ctx)
	if err != nil || len(attempts) != 1 || !attempts[0].ExitProven() {
		t.Fatalf("original child exit: %+v %v", attempts, err)
	}
	diagnostics, err := os.ReadFile(e.stderr.Name())
	testcheck.NoError(t, err)
	for _, cause := range []string{"staged output preparation failed", "staged output cleanup failed"} {
		if !strings.Contains(string(diagnostics), cause) {
			t.Errorf("standard error of the process does not explain %q: %s", cause, diagnostics)
		}
	}
}

func TestManagedChildExitRetiresItsOriginalHostInstance(t *testing.T) {
	e := newEnvironment(t, false)
	_, err := activate(e.ctx, e.host, exportRoots(e.ref))
	testcheck.NoError(t, err)
	attempt := originalAttempt(t, e)
	exited, err := e.runner.CloseAttempt(e.ctx, attempt)
	if err != nil || exited.State != runner.Exited {
		t.Fatalf("original child did not exit: %+v %v", exited, err)
	}

	wait, cancel := context.WithTimeout(e.ctx, 3*time.Second)
	defer cancel()
	testcheck.ErrorIs(t, e.host.WaitRetired(wait, e.ref.InstallationID), nil, "child exited while its original Host instance stayed current")
	record, err := e.store.Attempt(e.ctx, attempt.AttemptID)
	if err != nil || record.State() != framehost.AttemptReleased || storedExit(t, record).ProofID != exited.ProofID {
		t.Fatalf("retirement lost the original exit: %+v %v", record, err)
	}
	if _, err := activate(e.ctx, e.host, exportRoots(e.ref)); err != nil || e.source.programCalls.Load() != 2 {
		t.Fatalf("original retirement prevented a fresh execution: creations=%d %v", e.source.programCalls.Load(), err)
	}
}

func TestDisableDuringRealProcessSetupCannotPublishOrActivate(t *testing.T) {
	e := newEnvironment(t, true)
	result := make(chan error, 1)
	go func() { _, err := activate(e.ctx, e.host, exportRoots(e.ref)); result <- err }()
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
	testcheck.NoError(t, e.host.Disable(e.ctx, "echo", nil))
	select {
	case err := <-result:
		testcheck.Error(t, err, "withdrawn preparation published")
	case <-e.ctx.Done():
		t.Fatal(context.Cause(e.ctx))
	}
	testcheck.NoError(t, e.host.WaitRetired(e.ctx, "echo"))
	_, err := os.Stat(filepath.Join(e.directory, "activated"))
	testcheck.ErrorIs(t, err, os.ErrNotExist, "withdrawn setup activated")
	attempts, err := e.store.Attempts(e.ctx)
	if err != nil || len(attempts) != 1 || !attempts[0].ExitProven() {
		t.Fatalf("late preparation lost protection: %+v %v", attempts, err)
	}
}

type sourceCaptureProtocol struct {
	cleanupProtocol
	reuse    func()
	metadata transport.ExportMetadata
}

func (p *sourceCaptureProtocol) Prepare(setup framehost.Setup, metadata transport.ExportMetadata, maximum int) (transport.Connection, error) {
	p.reuse()
	p.metadata = metadata
	return p.cleanupProtocol.Prepare(setup, metadata, maximum)
}

func TestProcessCapturesSelectionBeforeCallingAnotherOwner(t *testing.T) {
	protocol := &sourceCaptureProtocol{cleanupProtocol: cleanupProtocol{connection: &cleanupConnection{}}}
	e := newConfiguredEnvironment(t, false, protocol, nil)
	original, err := framevalue.EncodeJSON("original metadata")
	testcheck.NoError(t, err)
	e.source.program.Metadata = transport.ExportMetadata{"selection": original}
	protocol.reuse = func() {
		e.source.program.Args[0] = "reused\x00argument"
		e.source.program.Env[0] = "reused\x00environment"
		delete(e.source.program.Metadata, "selection")
	}
	_, err = activate(e.ctx, e.host, exportRoots(e.ref))
	testcheck.ErrorIs(t, err, nil, "source reuse changed the selected command")
	testcheck.Equal(t, protocol.metadata["selection"], original, "source reuse changed the selected metadata")
}

func TestRealProcessDriverRejectsNativeObjectsBeforeCreationOrBusiness(t *testing.T) {
	e := newEnvironment(t, false)
	native, err := frame.NewContract[func() *int]("document.shared-native", "1")
	testcheck.NoError(t, err)
	testcheck.NoError(t, e.host.Register(native))
	for _, direction := range []string{"export", "import"} {
		declaration := frame.UnitDeclaration{ID: "backend", Profile: frame.LocalProcess, Exports: []frame.ExportDeclaration{{Name: "native", Contract: native.Ref()}}}
		if direction == "import" {
			declaration.Exports = []frame.ExportDeclaration{{Name: "echo", Contract: e.ref.Contract}}
			declaration.Imports = []frame.ImportDeclaration{{Slot: "shared", Contract: native.Ref(), Optional: true, Fixed: []frame.ExportRef{}}}
		}
		plugin, err := frame.Define(frame.Definition{Revision: framevalue.Hash([]byte(direction)), Units: []frame.Unit{{Declaration: declaration}}})
		testcheck.NoError(t, err)
		installation := frame.InstallationID("invalid-native-" + direction)
		_, err = e.host.Install(e.ctx, framehost.InstallationConfig{ID: installation, Plugin: plugin, Enabled: true})
		testcheck.NoError(t, err)
		root := frame.ExportRef{InstallationID: installation, Release: plugin.Revision(), UnitID: "backend", Export: declaration.Exports[0].Name, Contract: declaration.Exports[0].Contract}
		_, err = activate(e.ctx, e.host, exportRoots(root))
		testcheck.ErrorIs(t, err, frame.ErrContractMismatch, direction+": process profile accepted a synchronous shared object")
	}
	testcheck.Equal(t, e.source.programCalls.Load(), 0, "incompatible profile reached executable selection")
	_, err = os.Stat(filepath.Join(e.directory, "prepared"))
	testcheck.ErrorIs(t, err, os.ErrNotExist, "incompatible profile reached the actual backend setup")
	prepared, err := activate(e.ctx, e.host, exportRoots(e.ref))
	testcheck.NoError(t, err)
	binding, err := prepared.Snapshot()
	testcheck.NoError(t, err)
	if len(binding.Roots) != 1 || binding.Roots[0] != e.ref || e.source.programCalls.Load() != 1 {
		t.Fatal("profile rejection changed the independent Portable binding")
	}
	testcheck.NoError(t, e.host.Disable(context.WithoutCancel(e.ctx), "echo", nil))
	testcheck.NoError(t, e.host.WaitRetired(e.ctx, "echo"))
}

func TestUnsupportedPortableDescriptorDoesNotCreateAnAttempt(t *testing.T) {
	e := newEnvironment(t, false)
	descriptor := []byte(`{"type":"string"}`)
	ref := frame.ContractRef{Name: "domain.data", Version: "1", Kind: frame.ServiceKind, Mode: frame.PortableMode, Digest: framevalue.Hash(descriptor)}
	contract, err := frame.BindContract[string](ref, descriptor)
	testcheck.NoError(t, err)
	testcheck.NoError(t, e.host.Register(contract))
	definition, err := frame.Define(frame.Definition{Revision: framevalue.Hash([]byte("data")), Units: []frame.Unit{{Declaration: frame.UnitDeclaration{ID: "backend", Profile: frame.LocalProcess, Exports: []frame.ExportDeclaration{{Name: "data", Contract: ref}}}}}})
	testcheck.NoError(t, err)
	_, err = e.host.Install(e.ctx, framehost.InstallationConfig{ID: "data", Plugin: definition, Enabled: true})
	testcheck.NoError(t, err)
	_, err = activate(e.ctx, e.host, exportRoots(frame.ExportRef{InstallationID: "data", Release: definition.Revision(), UnitID: "backend", Export: "data", Contract: ref}))
	testcheck.ErrorIs(t, err, frame.ErrContractMismatch, "descriptor not refused")
	attempts, err := e.store.Attempts(e.ctx)
	if err != nil || len(attempts) != 0 {
		t.Fatalf("invalid descriptor created attempts: %v %v", attempts, err)
	}
}

type contentSource func(context.Context, framehost.UnitBinding) (managed.Program, error)

func (s contentSource) Program(ctx context.Context, binding framehost.UnitBinding) (managed.Program, error) {
	return s(ctx, binding)
}

type saturatedProcessDriver struct{ process *managed.Driver }

func (d saturatedProcessDriver) Profile() frame.Profile { return d.process.Profile() }

func (d saturatedProcessDriver) Prepare(ctx context.Context, setup framehost.Setup) ([]frame.ExportValue, error) {
	for ctx.Err() == nil {
		_, err := setup.Cleanup("occupied capacity", func() error { return nil })
		if errors.Is(err, frame.ErrCapacity) {
			return d.process.Prepare(ctx, setup)
		}
		if err != nil {
			return nil, err
		}
	}
	return nil, ctx.Err()
}

func contentHost(t *testing.T, source contentSource, saturated bool) (framehost.Host, frame.UnitRef) {
	t.Helper()
	gate := framehost.NewAdmission()
	store, err := sqlite.Open(t.Context(), sqlite.Config{Path: filepath.Join(t.TempDir(), "state.sqlite"), Admission: gate})
	testcheck.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	host, err := framehost.New(t.Context(), framehost.Config{Authority: store})
	testcheck.NoError(t, err)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, _ = host.Close(ctx)
	})
	processDriver, err := managed.New(managed.Config{
		Supervisor: managed.SupervisorForTest(&exitCapacityRunner{}), Host: host, Source: source,
		CloseTimeout: time.Second, MaxFrameBytes: 4096,
	})
	testcheck.NoError(t, err)
	var driver framehost.Driver = processDriver
	if saturated {
		driver = saturatedProcessDriver{process: processDriver}
	}
	testcheck.NoError(t, host.RegisterDriver(driver))
	unit := installTestUnit(t.Context(), t, host, "provider", frame.Unit{
		Declaration: frame.UnitDeclaration{ID: "worker", Profile: frame.LocalProcess},
	})
	return host, unit
}

func TestContentCapacityIsReservedBeforeSourceAcquisition(t *testing.T) {
	var acquisitions atomic.Int32
	host, unit := contentHost(t, func(context.Context, framehost.UnitBinding) (managed.Program, error) {
		acquisitions.Add(1)
		return managed.Program{}, errors.New("source must not run without ownership capacity")
	}, true)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	_, err := activate(ctx, host, unitRoot(unit))
	testcheck.ErrorIs(t, err, frame.ErrCapacity, "saturated resource admission")
	testcheck.Equal(t, acquisitions.Load(), 0, "source acquired content before its cleanup capacity was reserved")
}

func TestSourceFailureRetainsItsReturnedContentLease(t *testing.T) {
	file, err := os.CreateTemp(t.TempDir(), "content-")
	testcheck.NoError(t, err)
	t.Cleanup(func() { _ = file.Close() })
	resolutionFailure := errors.New("program resolution failed after content acquisition")
	releaseFailure := errors.New("content lease release temporarily failed")
	var releases atomic.Int32
	host, unit := contentHost(t, func(context.Context, framehost.UnitBinding) (managed.Program, error) {
		return managed.Program{ReleaseContent: func() error {
			releases.Add(1)
			return releaseFailure
		}}, resolutionFailure
	}, false)
	_, err = activate(t.Context(), host, unitRoot(unit))
	testcheck.ErrorIs(t, err, resolutionFailure, "source failure was lost")
	if outcome, err := host.Close(t.Context()); outcome.Released || !errors.Is(err, releaseFailure) {
		t.Fatalf("failed content cleanup lost its owner: %+v %v", outcome, err)
	}
	_, err = file.Stat()
	testcheck.ErrorIs(t, err, nil, "fixture content closed before release")
	if outcome, err := host.Close(t.Context()); outcome.Released || !errors.Is(err, releaseFailure) || releases.Load() != 1 {
		t.Fatalf("repeated wait replaced the original cleanup: %+v releases=%d error=%v", outcome, releases.Load(), err)
	}
}

func TestSourceFailureReleasesOnlyReturnedContent(t *testing.T) {
	for _, returned := range []bool{false, true} {
		failure := errors.New("program resolution failed")
		var releases atomic.Int32
		host, unit := contentHost(t, func(context.Context, framehost.UnitBinding) (managed.Program, error) {
			if !returned {
				return managed.Program{}, failure
			}
			return managed.Program{ReleaseContent: func() error { releases.Add(1); return nil }}, failure
		}, false)
		_, err := activate(t.Context(), host, unitRoot(unit))
		testcheck.ErrorIs(t, err, failure, "source failure")
		if outcome, err := host.Close(t.Context()); !outcome.Released || (releases.Load() == 1) != returned {
			t.Fatalf("content release ownership: returned=%t %+v releases=%d error=%v", returned, outcome, releases.Load(), err)
		}
	}
}
