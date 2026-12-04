package managed_test

import (
	"context"
	json "encoding/json/v2"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Tangerg/frame/internal/runner"
	"github.com/Tangerg/frame/sdk/go"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	"github.com/Tangerg/frame/sdk/go/managed"
	"github.com/Tangerg/frame/sdk/go/sqlite"
	"github.com/Tangerg/frame/sdk/go/value"
)

type settlementRunner struct {
	*runner.Server
	launch      func(context.Context, runner.LaunchRequest) (runner.LaunchResult, error)
	acknowledge func(runner.ExitReceipt) error
	calls       atomic.Int32
	closeCalls  atomic.Int32
	unreachable atomic.Bool
}

const capacityProfile framehost.Profile = "test-resource-capacity"

type capacityProtocol struct{ cleanupProtocol }

func (capacityProtocol) Profile() framehost.Profile { return capacityProfile }

type capacityPreparation struct{ driver *managed.Driver }

func (capacityPreparation) Profile() framehost.Profile { return capacityProfile }

func (p capacityPreparation) Prepare(ctx context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
	var last frame.ResourceHandle
	for {
		resource, err := setup.Own(frame.Resource{Name: "reserved preparation", Close: func(context.Context) (frame.ReleaseState, error) { return frame.ResourceReleased, nil }})
		if errors.Is(err, frame.ErrCapacity) {
			break
		}
		if err != nil {
			return nil, err
		}
		last = resource
	}
	if err := last.ConfirmReleased(nil); err != nil {
		return nil, err
	}
	return p.driver.Prepare(ctx, setup)
}

func TestDriverRefusesAnotherHostSharingItsStore(t *testing.T) {
	e := newSettlementEnvironment(t)
	other, err := framehost.New(t.Context(), framehost.Config{Authority: e.store, Drivers: []framehost.Driver{e.driver}})
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close(t.Context())
	unit := installTestUnit(t, t.Context(), other, "other-provider", framehost.Unit{
		Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.LocalProcess},
	})
	if _, err := other.ActivateUnit(t.Context(), "", unit); !errors.Is(err, framehost.ErrFenced) || e.source.programCalls.Load() != 0 {
		t.Fatalf("foreign setup reached the program source: calls=%d, err=%v", e.source.programCalls.Load(), err)
	}
}

func TestPreparationReservesExitBeforeDurableCreation(t *testing.T) {
	e := newSettlementEnvironment(t)
	driver, err := managed.New(managed.Config{Supervisor: managed.SupervisorForTest(e.runner), Host: e.host, Source: e.source, CloseTimeout: time.Second, MaxFrameBytes: 4096, Protocol: capacityProtocol{cleanupProtocol{connection: &cleanupConnection{}}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.host.RegisterDriver(capacityPreparation{driver}); err != nil {
		t.Fatal(err)
	}
	unit := installTestUnit(t, t.Context(), e.host, "capacity-provider", framehost.Unit{
		Declaration: framehost.UnitDeclaration{ID: "main", Profile: capacityProfile},
	})
	if _, err := e.host.ActivateUnit(t.Context(), "", unit); !errors.Is(err, frame.ErrCapacity) {
		t.Fatalf("preparation did not reach the original resource limit: %v", err)
	}
	if outcome, err := e.host.Close(t.Context()); !outcome.Released || err != nil {
		t.Fatalf("refused preparation did not retire: %+v, %v", outcome, err)
	}
	records, err := e.store.Attempts(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 0 {
		t.Errorf("preparation without an exit reservation wrote compensating attempt records: %+v", records)
	}
	if e.runner.calls.Load() != 0 || e.contentReleased.Load() != 1 {
		t.Errorf("refused preparation dispatched or lost content ownership: launches=%d, content releases=%d", e.runner.calls.Load(), e.contentReleased.Load())
	}
}

func (r *settlementRunner) Launch(ctx context.Context, request runner.LaunchRequest) (runner.LaunchResult, error) {
	r.calls.Add(1)
	if r.launch != nil {
		return r.launch(ctx, request)
	}
	return r.Server.Launch(ctx, request)
}

func (*settlementRunner) Attach(context.Context, runner.AttemptRef) (io.ReadWriteCloser, error) {
	return nil, errors.New("fixture does not attach a refused launch")
}

func (r *settlementRunner) CloseAttempt(ctx context.Context, ref runner.AttemptRef) (runner.Observation, error) {
	r.closeCalls.Add(1)
	if r.unreachable.Load() {
		return runner.Observation{}, frame.ErrProcessUnavailable
	}
	return r.Server.CloseAttempt(ctx, ref)
}

func (r *settlementRunner) AcknowledgeExit(ctx context.Context, receipt runner.ExitReceipt) error {
	if err := r.Server.AcknowledgeExit(ctx, receipt); err != nil {
		return err
	}
	if r.acknowledge != nil {
		return r.acknowledge(receipt)
	}
	return nil
}

type settlementEnvironment struct {
	owner           frame.Lifetime
	host            framehost.Host
	store           sqlite.Store
	driver          *managed.Driver
	runner          *settlementRunner
	source          *source
	unit            framehost.UnitRef
	contentReleased atomic.Int32
}

func newSettlementEnvironment(t *testing.T) *settlementEnvironment {
	t.Helper()
	e := &settlementEnvironment{owner: frame.NewLifetime(t.Context())}
	server, err := runner.Open(runner.Config{Directory: filepath.Join(t.TempDir(), "runner"), MaxAttempts: 1})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := server.Close(); err != nil {
			t.Error(err)
		}
	})
	e.runner = &settlementRunner{Server: server}
	admission := framehost.NewAdmission()
	e.store, err = sqlite.Open(t.Context(), sqlite.Config{Path: filepath.Join(t.TempDir(), "state.sqlite"), Admission: admission})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := e.store.Close(); err != nil {
			t.Error(err)
		}
	})
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(executable)
	if err != nil {
		t.Fatal(err)
	}
	e.source = &source{program: managed.Program{
		Command: executable, ExecutableDigest: value.Hash(data), Args: []string{"-test.run=^TestLocalProcessHelper$"},
		ReleaseContent: func() error { e.contentReleased.Add(1); return nil },
	}}
	e.host, err = framehost.New(t.Context(), framehost.Config{Lifetime: e.owner, Authority: e.store})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if outcome, err := e.host.Close(ctx); !outcome.Released {
			t.Errorf("host close: %+v %v", outcome, err)
		}
	})
	e.driver, err = managed.New(managed.Config{Supervisor: managed.SupervisorForTest(e.runner), Host: e.host, Source: e.source, CloseTimeout: time.Second, MaxFrameBytes: 4096, Protocol: cleanupProtocol{connection: &cleanupConnection{}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.host.RegisterDriver(e.driver); err != nil {
		t.Fatal(err)
	}
	e.unit = installTestUnit(t, t.Context(), e.host, "provider", framehost.Unit{
		Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.LocalProcess},
	})
	return e
}

func (e *settlementEnvironment) assertRunnerExit(t *testing.T, state runner.State) {
	t.Helper()
	e.assertReleased(t, "runner-exit")
	records, err := e.store.Attempts(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var receipt runner.ExitReceipt
	if err := json.Unmarshal(records[0].Proof.Evidence, &receipt); err != nil || receipt.State != state {
		t.Fatalf("runner proof settled %q, want %q: %v", receipt.State, state, err)
	}
}

func (e *settlementEnvironment) assertReleased(t *testing.T, kind string) {
	t.Helper()
	wait, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for {
		outcome, err := e.host.Close(wait)
		if outcome.Released {
			break
		}
		select {
		case <-tick.C:
		case <-wait.Done():
			t.Fatalf("original resources retained: %+v %v", outcome, err)
		}
	}
	records, err := e.store.Attempts(t.Context())
	if err != nil || len(records) != 1 || records[0].State() != framehost.AttemptReleased || records[0].Proof == nil || records[0].Proof.Kind != kind {
		t.Fatalf("original attempt not settled by %s: %+v %v", kind, records, err)
	}
	dependencies, err := e.store.ExecutionDependencies(t.Context())
	if err != nil || len(dependencies) != 0 || e.contentReleased.Load() != 1 || e.runner.calls.Load() != 1 {
		t.Fatalf("release ownership: dependencies=%+v released=%d launches=%d error=%v", dependencies, e.contentReleased.Load(), e.runner.calls.Load(), err)
	}
}

func TestInvalidProgramDoesNotRecordAnAttempt(t *testing.T) {
	e := newSettlementEnvironment(t)
	e.source.program.Args = []string{"\xff"}
	if _, err := e.host.ActivateUnit(t.Context(), "application", e.unit); !errors.Is(err, frame.ErrInvalid) {
		t.Fatalf("program admission: %v", err)
	}
	if outcome, err := e.host.Close(t.Context()); !outcome.Released {
		t.Fatalf("invalid program cleanup: %+v %v", outcome, err)
	}
	records, err := e.store.Attempts(t.Context())
	if err != nil || len(records) != 0 || e.runner.calls.Load() != 0 || e.contentReleased.Load() != 1 {
		t.Fatalf("invalid program acquired durable creation responsibility: %+v launches=%d released=%d error=%v", records, e.runner.calls.Load(), e.contentReleased.Load(), err)
	}
}

func TestOriginalUndispatchedLaunchReleasesApprovedAttempt(t *testing.T) {
	e := newSettlementEnvironment(t)
	cause := errors.New("cancelled immediately after durable approval")
	e.runner.launch = func(ctx context.Context, request runner.LaunchRequest) (runner.LaunchResult, error) {
		wait, cancel := context.WithCancelCause(ctx)
		cancel(cause)
		return e.runner.Server.Launch(wait, request)
	}
	if _, err := e.host.ActivateUnit(t.Context(), "application", e.unit); !errors.Is(err, context.Canceled) || !errors.Is(err, cause) {
		t.Fatalf("original cancellation: %v", err)
	}
	e.assertReleased(t, "not-dispatched")
}

func TestCapacityRefusalSettlesTheOriginalAttemptInTheCurrentEpoch(t *testing.T) {
	e := newSettlementEnvironment(t)
	if err := e.runner.Fence(t.Context(), e.store.Epoch()); err != nil {
		t.Fatal(err)
	}
	identity, err := e.runner.Identity(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	program := e.source.program
	occupied := runner.LaunchRequest{AttemptRef: runner.AttemptRef{AttemptID: "occupied", Epoch: identity.Epoch, RunnerID: identity.ID}, Command: program.Command, ExecutableDigest: program.ExecutableDigest, Args: program.Args, Directory: program.Directory, Env: program.Env, Configuration: value.Hash(nil)}
	if _, err := e.runner.Server.Launch(t.Context(), occupied); err != nil {
		t.Fatal(err)
	}
	if _, err := e.runner.CloseAttempt(t.Context(), occupied.AttemptRef); err != nil {
		t.Fatal(err)
	}
	if _, err := e.host.ActivateUnit(t.Context(), "application", e.unit); !errors.Is(err, frame.ErrCapacity) {
		t.Fatalf("capacity refusal: %v", err)
	}
	e.assertRunnerExit(t, runner.NotCreated)
}

func TestReconcileNeverReplacesAnUnknownLaunchWithAnUndispatchedRetry(t *testing.T) {
	e := newSettlementEnvironment(t)
	var original runner.LaunchRequest
	e.runner.launch = func(ctx context.Context, request runner.LaunchRequest) (runner.LaunchResult, error) {
		if e.runner.calls.Load() == 1 {
			original = request
			return runner.LaunchResult{}, runner.ErrUnknown
		}
		cancelled, cancel := context.WithCancel(ctx)
		cancel()
		return e.runner.Server.Launch(cancelled, request)
	}
	if _, err := e.host.ActivateUnit(t.Context(), "application", e.unit); !errors.Is(err, runner.ErrUnknown) {
		t.Fatalf("unknown launch: %v", err)
	}
	if outcome, _ := e.host.Close(t.Context()); outcome.Released {
		t.Fatal("unknown dispatch released its original dependency")
	}
	if err := e.driver.Reconcile(t.Context(), original.AttemptID); !errors.Is(err, runner.ErrNotFound) {
		t.Fatalf("missing original acceptance became evidence: %v", err)
	}
	records, err := e.store.Attempts(t.Context())
	dependencies, dependenciesErr := e.store.ExecutionDependencies(t.Context())
	if err != nil || dependenciesErr != nil || len(records) != 1 || records[0].ExitProven() || len(dependencies) != 1 || e.contentReleased.Load() != 0 || e.runner.calls.Load() != 1 {
		t.Fatalf("unknown attempt changed: %+v dependencies=%+v launches=%d released=%d errors=%v/%v", records, dependencies, e.runner.calls.Load(), e.contentReleased.Load(), err, dependenciesErr)
	}
	if _, err := e.runner.Server.Launch(t.Context(), original); err != nil {
		t.Fatal(err)
	}
	if err := e.driver.Reconcile(t.Context(), original.AttemptID); err != nil {
		t.Fatalf("late original acceptance: %v", err)
	}
	e.assertRunnerExit(t, runner.Exited)
}

func TestReturningRunnerReleasesOriginalExecutionAndContent(t *testing.T) {
	e := newSettlementEnvironment(t)
	e.runner.unreachable.Store(true)
	defer e.runner.unreachable.Store(false)
	if _, err := e.host.ActivateUnit(t.Context(), "application", e.unit); err == nil {
		t.Fatal("fixture activation unexpectedly attached")
	}
	first, err := e.host.Close(t.Context())
	if first.Released || !errors.Is(err, frame.ErrUnconfirmedRelease) || e.contentReleased.Load() != 0 {
		t.Fatalf("disconnected original execution: %+v, %v", first, err)
	}
	e.runner.unreachable.Store(false)
	wait, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	last, _ := e.owner.BeginClose(frame.ErrClosed).WaitReleased(wait)
	if last.ID != first.ID || !last.Released || e.runner.calls.Load() != 1 || e.contentReleased.Load() != 1 {
		t.Fatalf("settlement replaced the close or relaunched: %+v, launches=%d", last, e.runner.calls.Load())
	}
	e.assertRunnerExit(t, runner.Exited)
}

func TestReconcileContinuesTheStoredExitHandoff(t *testing.T) {
	e := newSettlementEnvironment(t)
	var receipts []runner.ExitReceipt
	e.runner.acknowledge = func(receipt runner.ExitReceipt) error {
		receipts = append(receipts, receipt)
		if len(receipts) == 1 {
			return errors.New("exit acknowledgement lost after the runner accepted it")
		}
		return nil
	}
	if _, err := e.host.ActivateUnit(t.Context(), "application", e.unit); err == nil {
		t.Fatal("fixture activation unexpectedly attached")
	}
	if outcome, err := e.host.Close(t.Context()); outcome.Released || !errors.Is(err, frame.ErrUnconfirmedRelease) {
		t.Fatalf("lost acknowledgement released the original resource: %+v %v", outcome, err)
	}
	records, err := e.store.Attempts(t.Context())
	if err != nil || len(records) != 1 || records[0].State() != framehost.AttemptHandoff || !records[0].ExitProven() {
		t.Fatalf("lost acknowledgement discarded the accepted proof: %+v %v", records, err)
	}
	if err := e.driver.Reconcile(t.Context(), records[0].Attempt.ID); err != nil {
		t.Fatal(err)
	}
	e.assertRunnerExit(t, runner.Exited)
	if e.runner.closeCalls.Load() != 1 || len(receipts) != 2 || receipts[0] != receipts[1] {
		t.Fatalf("handoff recovery changed the original operation: close calls=%d, receipts=%+v", e.runner.closeCalls.Load(), receipts)
	}
}

func TestCallerCancellationJoinsADispatchedCreation(t *testing.T) {
	e := newSettlementEnvironment(t)
	activation, cancel := context.WithCancelCause(t.Context())
	cause := errors.New("caller stopped waiting after dispatch")
	joined := make(chan bool, 1)
	e.runner.launch = func(ctx context.Context, request runner.LaunchRequest) (runner.LaunchResult, error) {
		cancel(cause)
		joined <- ctx.Done() == nil
		return e.runner.Server.Launch(ctx, request)
	}
	if _, err := e.host.ActivateUnit(activation, "application", e.unit); err == nil {
		t.Fatal("fixture activation unexpectedly attached")
	}
	if !<-joined {
		t.Fatal("a dispatched creation remained cancelable by its caller")
	}
	e.assertRunnerExit(t, runner.Exited)
}
