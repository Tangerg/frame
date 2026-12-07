package managed_test

import (
	"bytes"
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Tangerg/frame/internal/runner"
	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	"github.com/Tangerg/frame/sdk/go/managed"
	"github.com/Tangerg/frame/sdk/go/process"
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
	testcheck.NoError(t, err)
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
	testcheck.NoError(t, err)
	testcheck.NoError(t, e.host.RegisterDriver(capacityPreparation{driver}))
	unit := installTestUnit(t, t.Context(), e.host, "capacity-provider", framehost.Unit{
		Declaration: framehost.UnitDeclaration{ID: "main", Profile: capacityProfile},
	})
	_, err = e.host.ActivateUnit(t.Context(), "", unit)
	testcheck.ErrorIs(t, err, frame.ErrCapacity, "preparation did not reach the original resource limit")
	if outcome, err := e.host.Close(t.Context()); !outcome.Released || err != nil {
		t.Fatalf("refused preparation did not retire: %+v, %v", outcome, err)
	}
	records, err := e.store.Attempts(t.Context())
	testcheck.NoError(t, err)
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
	testcheck.NoError(t, err)
	t.Cleanup(func() { testcheck.Check(t, server.Close()) })
	e.runner = &settlementRunner{Server: server}
	admission := framehost.NewAdmission()
	e.store, err = sqlite.Open(t.Context(), sqlite.Config{Path: filepath.Join(t.TempDir(), "state.sqlite"), Admission: admission})
	testcheck.NoError(t, err)
	t.Cleanup(func() { testcheck.Check(t, e.store.Close()) })
	executable, err := os.Executable()
	testcheck.NoError(t, err)
	data, err := os.ReadFile(executable)
	testcheck.NoError(t, err)
	e.source = &source{program: managed.Program{
		Command: executable, ExecutableDigest: value.Hash(data), Args: []string{"-test.run=^TestLocalProcessHelper$"},
		ReleaseContent: func() error { e.contentReleased.Add(1); return nil },
	}}
	e.host, err = framehost.New(t.Context(), framehost.Config{Lifetime: e.owner, Authority: e.store})
	testcheck.NoError(t, err)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if outcome, err := e.host.Close(ctx); !outcome.Released {
			t.Errorf("host close: %+v %v", outcome, err)
		}
	})
	e.driver, err = managed.New(managed.Config{Supervisor: managed.SupervisorForTest(e.runner), Host: e.host, Source: e.source, CloseTimeout: time.Second, MaxFrameBytes: 4096, Protocol: cleanupProtocol{connection: &cleanupConnection{}}})
	testcheck.NoError(t, err)
	testcheck.NoError(t, e.host.RegisterDriver(e.driver))
	e.unit = installTestUnit(t, t.Context(), e.host, "provider", framehost.Unit{
		Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.LocalProcess},
	})
	return e
}

func (e *settlementEnvironment) assertRunnerExit(t *testing.T, state runner.State) {
	t.Helper()
	e.assertReleased(t, "runner-exit")
	records, err := e.store.Attempts(t.Context())
	testcheck.NoError(t, err)
	var receipt runner.ExitReceipt
	if err := jsonv2.Unmarshal(records[0].Proof.Evidence, &receipt); err != nil || receipt.State != state {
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
	_, err := e.host.ActivateUnit(t.Context(), "application", e.unit)
	testcheck.ErrorIs(t, err, frame.ErrInvalid, "program admission")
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
	testcheck.NoError(t, e.runner.Fence(t.Context(), e.store.Epoch()))
	identity, err := e.runner.Identity(t.Context())
	testcheck.NoError(t, err)
	program := e.source.program
	occupied := runner.LaunchRequest{AttemptRef: runner.AttemptRef{AttemptID: "occupied", Epoch: identity.Epoch, RunnerID: identity.ID}, Command: program.Command, ExecutableDigest: program.ExecutableDigest, Args: program.Args, Directory: program.Directory, Env: program.Env, Configuration: value.Hash(nil)}
	_, err = e.runner.Server.Launch(t.Context(), occupied)
	testcheck.NoError(t, err)
	_, err = e.runner.CloseAttempt(t.Context(), occupied.AttemptRef)
	testcheck.NoError(t, err)
	_, err = e.host.ActivateUnit(t.Context(), "application", e.unit)
	testcheck.ErrorIs(t, err, frame.ErrCapacity, "capacity refusal")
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
	_, err := e.host.ActivateUnit(t.Context(), "application", e.unit)
	testcheck.ErrorIs(t, err, runner.ErrUnknown, "unknown launch")
	if outcome, _ := e.host.Close(t.Context()); outcome.Released {
		t.Fatal("unknown dispatch released its original dependency")
	}
	testcheck.ErrorIs(t, e.driver.Reconcile(t.Context(), original.AttemptID), runner.ErrNotFound, "missing original acceptance became evidence")
	records, err := e.store.Attempts(t.Context())
	dependencies, dependenciesErr := e.store.ExecutionDependencies(t.Context())
	if err != nil || dependenciesErr != nil || len(records) != 1 || records[0].ExitProven() || len(dependencies) != 1 || e.contentReleased.Load() != 0 || e.runner.calls.Load() != 1 {
		t.Fatalf("unknown attempt changed: %+v dependencies=%+v launches=%d released=%d errors=%v/%v", records, dependencies, e.runner.calls.Load(), e.contentReleased.Load(), err, dependenciesErr)
	}
	_, err = e.runner.Server.Launch(t.Context(), original)
	testcheck.NoError(t, err)
	testcheck.ErrorIs(t, e.driver.Reconcile(t.Context(), original.AttemptID), nil, "late original acceptance")
	e.assertRunnerExit(t, runner.Exited)
}

func TestReturningRunnerReleasesOriginalExecutionAndContent(t *testing.T) {
	e := newSettlementEnvironment(t)
	e.runner.unreachable.Store(true)
	defer e.runner.unreachable.Store(false)
	_, err := e.host.ActivateUnit(t.Context(), "application", e.unit)
	testcheck.Error(t, err, "fixture activation unexpectedly attached")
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
	_, err := e.host.ActivateUnit(t.Context(), "application", e.unit)
	testcheck.Error(t, err, "fixture activation unexpectedly attached")
	if outcome, err := e.host.Close(t.Context()); outcome.Released || !errors.Is(err, frame.ErrUnconfirmedRelease) {
		t.Fatalf("lost acknowledgement released the original resource: %+v %v", outcome, err)
	}
	records, err := e.store.Attempts(t.Context())
	if err != nil || len(records) != 1 || records[0].State() != framehost.AttemptHandoff || !records[0].ExitProven() {
		t.Fatalf("lost acknowledgement discarded the accepted proof: %+v %v", records, err)
	}
	testcheck.NoError(t, e.driver.Reconcile(t.Context(), records[0].Attempt.ID))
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
	_, err := e.host.ActivateUnit(activation, "application", e.unit)
	testcheck.Error(t, err, "fixture activation unexpectedly attached")
	if !<-joined {
		t.Fatal("a dispatched creation remained cancelable by its caller")
	}
	e.assertRunnerExit(t, runner.Exited)
}

type exitCapacityRunner struct {
	mu           sync.Mutex
	identity     runner.Identity
	observation  runner.Observation
	launches     int
	acknowledged []runner.ExitReceipt
}

func (r *exitCapacityRunner) Identity(context.Context) (runner.Identity, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.identity, nil
}

func (r *exitCapacityRunner) Fence(_ context.Context, epoch uint64) error {
	r.mu.Lock()
	r.identity.Epoch = epoch
	r.mu.Unlock()
	return nil
}

func (r *exitCapacityRunner) Launch(_ context.Context, request runner.LaunchRequest) (runner.LaunchResult, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.launches++
	r.observation.AttemptID = request.AttemptID
	r.observation.Epoch = request.Epoch
	r.observation.RunnerID = request.RunnerID
	r.observation.State = runner.Running
	return runner.LaunchResult{Observation: r.observation}, nil
}

type emptyProcessStream struct{ bytes.Buffer }

func (*emptyProcessStream) Close() error { return nil }

func (*exitCapacityRunner) Attach(context.Context, runner.AttemptRef) (io.ReadWriteCloser, error) {
	return &emptyProcessStream{}, nil
}

func (r *exitCapacityRunner) Inspect(_ context.Context, ref runner.AttemptRef) (runner.Observation, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.observation.AttemptRef != ref {
		return runner.Observation{}, runner.ErrFenced
	}
	return r.observation, nil
}

func (r *exitCapacityRunner) CloseAttempt(_ context.Context, ref runner.AttemptRef) (runner.Observation, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.observation.AttemptRef != ref {
		return runner.Observation{}, runner.ErrUnknown
	}
	r.observation.State = runner.Exited
	r.observation.PID = 1
	r.observation.ExitCode = new(0)
	return r.observation, nil
}

func (r *exitCapacityRunner) AcknowledgeExit(_ context.Context, receipt runner.ExitReceipt) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.observation.State != runner.Exited || r.observation.AttemptRef != (runner.AttemptRef{AttemptID: receipt.AttemptID, Epoch: receipt.Epoch, RunnerID: receipt.RunnerID}) || r.observation.ProofID != receipt.ProofID {
		return runner.ErrUnknown
	}
	r.acknowledged = append(r.acknowledged, receipt)
	return nil
}

func (*exitCapacityRunner) ProveAbsent(context.Context, runner.AttemptRef) (runner.AbsenceProof, error) {
	return runner.AbsenceProof{}, runner.ErrUnknown
}

type emptyProcessProgram struct{}

func (emptyProcessProgram) Program(context.Context, framehost.UnitBinding) (managed.Program, error) {
	return managed.Program{Command: "/approved/executable", ExecutableDigest: value.Hash(nil)}, nil
}

func exitCapacityHost(t *testing.T, requestBytes int, authority *exitCapacityRunner) (framehost.Host, sqlite.Store, framehost.UnitRef) {
	t.Helper()
	admission := framehost.NewAdmission()
	store, err := sqlite.Open(t.Context(), sqlite.Config{Path: filepath.Join(t.TempDir(), "state.sqlite"), Admission: admission, MaxRequestBytes: requestBytes})
	testcheck.NoError(t, err)
	t.Cleanup(func() { testcheck.Check(t, store.Close()) })
	host, err := framehost.New(t.Context(), framehost.Config{Authority: store})
	testcheck.NoError(t, err)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if outcome, err := host.Close(ctx); !outcome.Released {
			t.Errorf("host release: %v", err)
		}
	})
	driver, err := managed.New(managed.Config{Supervisor: managed.SupervisorForTest(authority), Host: host, Source: emptyProcessProgram{}, CloseTimeout: time.Second, MaxFrameBytes: 4096, Protocol: cleanupProtocol{connection: &cleanupConnection{}}})
	testcheck.NoError(t, err)
	testcheck.NoError(t, host.RegisterDriver(driver))
	plugin, err := framehost.Define(framehost.Definition{Revision: value.Hash(nil), Units: []framehost.Unit{{Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.LocalProcess}}}})
	testcheck.NoError(t, err)
	_, err = host.Install(t.Context(), framehost.InstallationConfig{ID: "provider", Plugin: plugin, Enabled: true})
	testcheck.NoError(t, err)
	return host, store, framehost.UnitRef{InstallationID: "provider", Release: plugin.Revision(), UnitID: "main"}
}

func TestRefusedAttemptRetiresWithoutDispatchOrRecovery(t *testing.T) {
	const requestBytes = 256
	authority := &exitCapacityRunner{identity: runner.Identity{ID: "original-runner"}}
	host, store, unit := exitCapacityHost(t, requestBytes, authority)
	_, err := host.ActivateUnit(t.Context(), "application", unit)
	testcheck.ErrorIs(t, err, frame.ErrCapacity, "oversized attempt was not refused")
	if outcome, err := host.Close(t.Context()); !outcome.Released || err != nil {
		t.Fatalf("refused preparation kept its original instance: %+v, %v", outcome, err)
	}
	testcheck.ErrorIs(t, host.Admission().RecoveryError(), nil, "definite refusal fenced healthy admission")
	records, err := store.Attempts(t.Context())
	if err != nil || len(records) != 0 {
		t.Fatalf("definite refusal gained durable protection: %+v, %v", records, err)
	}
	authority.mu.Lock()
	defer authority.mu.Unlock()
	if authority.launches != 0 {
		t.Errorf("refused preparation dispatched %d creations", authority.launches)
	}
}

func TestProcessExitProofIsIndependentOfTheRequestBudget(t *testing.T) {
	authority := &exitCapacityRunner{
		identity:    runner.Identity{ID: strings.Repeat("<", frame.MaxNameBytes)},
		observation: runner.Observation{ProofID: strings.Repeat("<", frame.MaxNameBytes)},
	}
	host, store, unit := exitCapacityHost(t, 2048, authority)
	_, err := host.ActivateUnit(t.Context(), "application", unit)
	testcheck.ErrorIs(t, err, nil, "an attempt within the request budget was refused")
	if outcome, err := host.Close(t.Context()); !outcome.Released || err != nil {
		t.Fatalf("maximal runner identity prevented release: released=%t error=%v", outcome.Released, err)
	}
	attempts, err := store.Attempts(t.Context())
	if err != nil || len(attempts) != 1 || attempts[0].State() != framehost.AttemptReleased {
		t.Fatalf("original exit was not durably settled: %+v %v", attempts, err)
	}
}

func TestProcessExitReceiptFitsWithoutRunnerDiagnostics(t *testing.T) {
	const requestBytes = 8192
	authority := &exitCapacityRunner{
		identity: runner.Identity{ID: strings.Repeat("<", frame.MaxNameBytes)},
		observation: runner.Observation{
			ProofID: strings.Repeat("<", frame.MaxNameBytes),
			Reason:  strings.Repeat("diagnostic", requestBytes),
		},
	}
	host, store, unit := exitCapacityHost(t, requestBytes, authority)
	_, err := host.ActivateUnit(t.Context(), "application", unit)
	testcheck.NoError(t, err)
	if outcome, err := host.Close(t.Context()); !outcome.Released || err != nil {
		t.Fatalf("runner diagnostics prevented original release: released=%t error=%v", outcome.Released, err)
	}
	attempts, err := store.Attempts(t.Context())
	if err != nil || len(attempts) != 1 || attempts[0].State() != framehost.AttemptReleased || attempts[0].Proof == nil {
		t.Fatalf("original exit was not durably acknowledged: %+v %v", attempts, err)
	}
	var receipt runner.ExitReceipt
	testcheck.ErrorIs(t, jsonv2.Unmarshal(attempts[0].Proof.Evidence, &receipt, jsonv2.RejectUnknownMembers(true)), nil, "exit evidence retained non-authoritative diagnostics")
	authority.mu.Lock()
	defer authority.mu.Unlock()
	if len(authority.acknowledged) != 1 || receipt != authority.acknowledged[0] || receipt.ProofID != authority.observation.ProofID {
		t.Fatalf("durable handoff replaced the original runner identity: %+v", receipt)
	}
	diagnostic, err := json.Marshal(authority.observation)
	if err != nil || len(diagnostic) <= requestBytes {
		t.Fatalf("fixture did not exceed durable proof capacity: bytes=%d error=%v", len(diagnostic), err)
	}
}

// A restart can replace the endpoint between two successful control calls.
// Each response here still comes from a real, independently owned runner.
type replaceAfterIdentity struct {
	managed.ControlForTest
	replacement managed.ControlForTest
}

func (r *replaceAfterIdentity) Identity(ctx context.Context) (runner.Identity, error) {
	identity, err := r.ControlForTest.Identity(ctx)
	if err == nil && r.replacement != nil {
		r.ControlForTest, r.replacement = r.replacement, nil
	}
	return identity, err
}

func TestRecoveryRequiresOriginalSealedNonCreationEvidence(t *testing.T) {
	for _, scenario := range []string{"same-runner", "replacement-runner", "replacement-after-identity"} {
		t.Run(scenario, func(t *testing.T) {
			directory := t.TempDir()
			original := startTestRunner(t)
			path := filepath.Join(directory, "state.sqlite")
			store, err := sqlite.Open(t.Context(), sqlite.Config{Path: path, Admission: framehost.NewAdmission()})
			testcheck.NoError(t, err)
			t.Cleanup(func() { _ = store.Close() })
			testcheck.NoError(t, original.Fence(t.Context(), store.Epoch()))
			identity, err := original.Identity(t.Context())
			testcheck.NoError(t, err)
			attempt := recordAttempt(t, store, identity)

			// The Host crashes after its durable approval and before Launch.
			testcheck.NoError(t, store.Close())
			store, err = sqlite.Open(t.Context(), sqlite.Config{Path: path, Admission: framehost.NewAdmission()})
			testcheck.NoError(t, err)
			var current managed.ControlForTest = original
			if scenario != "same-runner" {
				replacement := startTestRunner(t)
				current = replacement
				if scenario == "replacement-after-identity" {
					current = &replaceAfterIdentity{ControlForTest: original, replacement: replacement}
				}
			}
			source := &source{}
			host, err := framehost.New(t.Context(), framehost.Config{Authority: store})
			testcheck.NoError(t, err)
			defer host.Close(t.Context())
			driver, err := managed.New(managed.Config{Supervisor: managed.SupervisorForTest(current), Host: host, Source: source, CloseTimeout: time.Second, MaxFrameBytes: 1 << 20})
			testcheck.NoError(t, err)
			err = driver.Recover(t.Context())
			if scenario == "same-runner" && err != nil {
				t.Fatalf("original sealed runner could not prove non-creation: %v", err)
			}
			if scenario != "same-runner" && !errors.Is(err, runner.ErrUnknown) {
				t.Fatalf("a different authority converted missing state into proof: %v", err)
			}
			records, err := store.Attempts(t.Context())
			if err != nil || len(records) != 1 || records[0].Attempt.ID != attempt.ID {
				t.Fatalf("original attempt changed: %+v %v", records, err)
			}
			dependencies, err := store.ExecutionDependencies(t.Context())
			testcheck.NoError(t, err)
			if scenario == "same-runner" {
				if !records[0].ExitProven() || records[0].Proof == nil || records[0].Proof.Kind != "sealed-not-started" || records[0].Proof.Realm != identity.ID || len(dependencies) != 0 {
					t.Fatalf("original non-creation evidence was not settled: %+v %+v", records, dependencies)
				}
			} else if records[0].ExitProven() || records[0].Proof != nil || len(dependencies) != 1 || dependencies[0] != attempt.Source.ReleaseRef {
				t.Fatalf("unknown execution lost its exact protection: %+v %+v", records, dependencies)
			}
			testcheck.Equal(t, source.programCalls.Load(), 0, "recovery tried to recreate the approved attempt")
			_, err = original.Inspect(t.Context(), managed.RunnerAttemptForTest(attempt))
			testcheck.ErrorIs(t, err, runner.ErrNotFound, "the original runner received a replacement creation")
		})
	}
}

func recordAttempt(t *testing.T, store sqlite.Store, identity runner.Identity) framehost.Attempt {
	t.Helper()
	source := framehost.UnitRef{InstallationID: "original", Release: value.Hash([]byte("release")), UnitID: "backend"}
	attempt := framehost.Attempt{ID: "approved-before-crash", Epoch: store.Epoch(), Source: source, Units: []framehost.UnitBinding{{Source: source, Configuration: value.Hash([]byte(`{}`))}}, Realm: identity.ID, Profile: framehost.LocalProcess, Scope: "scope", ScopeGeneration: 1, Generation: 1}
	_, err := store.RecordAttempt(t.Context(), attempt)
	testcheck.NoError(t, err)
	return attempt
}

func TestRecoverOriginalExitHandoffAcrossHostRestart(t *testing.T) {
	for _, alreadyAcknowledged := range []bool{false, true} {
		name := "needs-runner-ack"
		if alreadyAcknowledged {
			name = "needs-host-confirmation"
		}
		t.Run(name, func(t *testing.T) {
			directory := t.TempDir()
			ctx := t.Context()
			hostPath := filepath.Join(directory, "state.sqlite")
			open := func() sqlite.Store {
				store, err := sqlite.Open(ctx, sqlite.Config{Path: hostPath, Admission: framehost.NewAdmission()})
				testcheck.NoError(t, err)
				return store
			}
			original := startTestRunner(t)
			store := open()
			testcheck.NoError(t, original.Fence(ctx, store.Epoch()))
			identity, err := original.Identity(ctx)
			testcheck.NoError(t, err)
			attempt := recordAttempt(t, store, identity)
			req := runner.LaunchRequest{AttemptRef: managed.RunnerAttemptForTest(attempt), Command: filepath.Join(directory, "missing"), ExecutableDigest: value.Hash([]byte("missing")), Configuration: attempt.Units[0].Configuration, Env: programEnvironment()}
			exit, err := original.Launch(ctx, req)
			if err == nil || exit.State != runner.NotCreated {
				t.Fatalf("failed start: %+v %v", exit, err)
			}
			receipt, err := exit.ExitReceipt()
			testcheck.NoError(t, err)
			evidence, err := jsonv2.Marshal(receipt)
			testcheck.NoError(t, err)
			proof := framehost.ExitProof{AttemptID: attempt.ID, Realm: attempt.Realm, ExitID: exit.ProofID, Kind: "runner-exit", Evidence: evidence}
			testcheck.NoError(t, store.AcceptExit(ctx, proof))
			if alreadyAcknowledged {
				testcheck.NoError(t, original.AcknowledgeExit(ctx, receipt))
			}
			testcheck.NoError(t, store.Close())
			store = open()
			defer store.Close()
			host, err := framehost.New(t.Context(), framehost.Config{Authority: store})
			testcheck.NoError(t, err)
			defer host.Close(t.Context())
			driver, err := managed.New(managed.Config{Supervisor: managed.SupervisorForTest(original), Host: host, Source: &source{}, CloseTimeout: time.Second, MaxFrameBytes: 1 << 20})
			testcheck.NoError(t, err)
			testcheck.NoError(t, driver.Recover(ctx))
			records, err := store.Attempts(ctx)
			if err != nil || len(records) != 1 || (records[0].State() == framehost.AttemptHandoff) || !records[0].ExitProven() || records[0].Proof.ExitID != exit.ProofID {
				t.Fatalf("unsettled original handoff: %+v %v", records, err)
			}
		})
	}
}

type cleanupProtocol struct{ connection *cleanupConnection }

func (cleanupProtocol) Profile() framehost.Profile { return framehost.LocalProcess }
func (p cleanupProtocol) Prepare(setup framehost.Setup, metadata process.ExportMetadata, _ int) (process.Connection, error) {
	for _, export := range setup.Unit().Exports {
		p.connection.values = append(p.connection.values, metadata.Export(export, frame.Handler(func(_ context.Context, invocation frame.Invocation) (value.JSON, error) {
			return invocation.Input(), nil
		})))
	}
	return p.connection, nil
}

type cleanupConnection struct {
	values      []framehost.ExportValue
	started     chan struct{}
	finishClose func(context.Context) error
	connect     func(context.Context) error
	closes      atomic.Int32
}

func (c *cleanupConnection) Connect(ctx context.Context, _ io.ReadWriteCloser) ([]framehost.ExportValue, error) {
	if c.connect != nil {
		if err := c.connect(ctx); err != nil {
			return nil, err
		}
	}
	return c.values, nil
}
func (c *cleanupConnection) Close(ctx context.Context) error {
	c.closes.Add(1)
	if c.started != nil {
		close(c.started)
	}
	if c.finishClose != nil {
		return c.finishClose(ctx)
	}
	return nil
}

func originalAttempt(t *testing.T, e *environment) runner.AttemptRef {
	t.Helper()
	attempts, err := e.store.Attempts(e.ctx)
	if err != nil || len(attempts) != 1 {
		t.Fatalf("original attempt: %+v %v", attempts, err)
	}
	attempt := attempts[0].Attempt
	return runner.AttemptRef{AttemptID: attempt.ID, Epoch: attempt.Epoch, RunnerID: attempt.Realm}
}

func TestReconcileRefusesChildProofBeforeOriginalProtocolCleanup(t *testing.T) {
	connection := &cleanupConnection{}
	e := newConfiguredEnvironment(t, false, cleanupProtocol{connection}, nil)
	_, err := e.host.Activate(e.ctx, e.ref)
	testcheck.NoError(t, err)
	ref := originalAttempt(t, e)
	_, err = e.runner.CloseAttempt(e.ctx, ref)
	testcheck.NoError(t, err)
	testcheck.ErrorIs(t, e.driver.Reconcile(e.ctx, ref.AttemptID), frame.ErrInvalid, "early reconciliation")
	attempts, err := e.store.Attempts(e.ctx)
	if err != nil || attempts[0].ExitProven() || attempts[0].Proof != nil {
		t.Fatalf("early reconciliation advanced exit handoff: %+v %v", attempts, err)
	}
	if outcome, err := e.host.Close(e.ctx); err != nil || !outcome.Released {
		t.Fatalf("original cleanup: %+v %v", outcome, err)
	}
	testcheck.Equal(t, connection.closes.Load(), 1, "protocol close calls")
}

func TestCloseDeadlineAndReconcileCannotReplaceRunningProtocolCleanup(t *testing.T) {
	finish := make(chan struct{})
	release := sync.OnceFunc(func() { close(finish) })
	defer release()
	connection := &cleanupConnection{started: make(chan struct{}), finishClose: func(context.Context) error { <-finish; return nil }}
	e := newConfiguredEnvironment(t, false, cleanupProtocol{connection}, nil)
	_, err := e.host.Activate(e.ctx, e.ref)
	testcheck.NoError(t, err)
	ref := originalAttempt(t, e)
	wait, cancel := context.WithTimeout(e.ctx, 100*time.Millisecond)
	defer cancel()
	type closeResult struct {
		outcome frame.CloseOutcome
		err     error
	}
	closed := make(chan closeResult, 1)
	go func() {
		outcome, err := e.host.Close(wait)
		closed <- closeResult{outcome, err}
	}()
	testcheck.Await(t, e.ctx, connection.started, "connection.started")
	_, err = e.runner.CloseAttempt(e.ctx, ref)
	testcheck.NoError(t, err)
	testcheck.ErrorIs(t, e.driver.Reconcile(e.ctx, ref.AttemptID), frame.ErrInvalid, "running cleanup accepted child-only proof")
	result := <-closed
	if result.outcome.Released || len(result.outcome.Pending) == 0 || !errors.Is(result.err, context.DeadlineExceeded) {
		t.Fatalf("unfinished cleanup lost its owner: %+v %v", result.outcome, result.err)
	}
	release()
	if outcome, err := e.host.Close(e.ctx); err != nil || !outcome.Released {
		t.Fatalf("join original cleanup: %+v %v", outcome, err)
	}
	testcheck.Equal(t, connection.closes.Load(), 1, "deadline or reconciliation repeated cleanup")
}

func TestReconcileAcceptsLateExitAfterOriginalLocalCleanup(t *testing.T) {
	closeDiagnostic := errors.New("original protocol close deadline")
	connection := &cleanupConnection{finishClose: func(ctx context.Context) error { <-ctx.Done(); return closeDiagnostic }}
	e := newConfiguredEnvironment(t, false, cleanupProtocol{connection}, closeDiagnostic)
	_, err := e.host.Activate(e.ctx, e.ref)
	testcheck.NoError(t, err)
	ref := originalAttempt(t, e)
	wait, cancel := context.WithTimeout(e.ctx, 4*time.Second)
	defer cancel()
	closed, err := e.host.Close(wait)
	if closed.Released || !errors.Is(err, frame.ErrUnconfirmedRelease) {
		t.Fatalf("missing child evidence was released: %+v %v", closed, err)
	}
	_, err = e.runner.CloseAttempt(e.ctx, ref)
	testcheck.NoError(t, err)
	testcheck.ErrorIs(t, e.driver.Reconcile(e.ctx, ref.AttemptID), nil, "late original exit")
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for {
		outcome, _ := e.host.Close(e.ctx)
		if outcome.ID != closed.ID {
			t.Fatalf("reconciliation replaced original close: %+v", outcome)
		}
		if outcome.Released {
			break
		}
		select {
		case <-tick.C:
		case <-e.ctx.Done():
			t.Fatalf("original release did not complete: %+v %v", outcome, context.Cause(e.ctx))
		}
	}
	testcheck.Equal(t, connection.closes.Load(), 1, "late evidence repeated protocol cleanup")
}

func TestCloseDeadlineKeepsOwnershipOfLateProtocolPreparation(t *testing.T) {
	entered, finish := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(finish) })
	defer release()
	connection := &cleanupConnection{connect: func(ctx context.Context) error {
		close(entered)
		<-finish
		return context.Cause(ctx)
	}}
	e := newConfiguredEnvironment(t, false, cleanupProtocol{connection}, nil)
	activated := make(chan error, 1)
	go func() { _, err := e.host.Activate(e.ctx, e.ref); activated <- err }()
	testcheck.Await(t, e.ctx, entered, "entered")
	wait, cancel := context.WithTimeout(e.ctx, 100*time.Millisecond)
	defer cancel()
	if outcome, err := e.host.Close(wait); outcome.Released || len(outcome.Pending) == 0 || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("unfinished preparation lost its owner: %+v %v", outcome, err)
	}
	testcheck.Equal(t, connection.closes.Load(), 0, "cleanup overtook original preparation")
	release()
	testcheck.Error(t, <-activated, "retiring preparation published an export")
	if outcome, err := e.host.Close(e.ctx); err != nil || !outcome.Released {
		t.Fatalf("late original preparation did not join: %+v %v", outcome, err)
	}
	testcheck.Equal(t, connection.closes.Load(), 1, "late preparation skipped or repeated original protocol cleanup")
}
