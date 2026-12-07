package managed_test

import (
	"context"
	json "encoding/json/v2"
	"errors"
	"io"
	"path/filepath"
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
			if source.programCalls.Load() != 0 {
				t.Fatal("recovery tried to recreate the approved attempt")
			}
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
			evidence, err := json.Marshal(receipt)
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
	if connection.closes.Load() != 1 {
		t.Fatalf("protocol close calls: %d", connection.closes.Load())
	}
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
	select {
	case <-connection.started:
	case <-e.ctx.Done():
		t.Fatal(context.Cause(e.ctx))
	}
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
	if connection.closes.Load() != 1 {
		t.Fatal("deadline or reconciliation repeated cleanup")
	}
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
	if err := e.driver.Reconcile(e.ctx, ref.AttemptID); err != nil {
		t.Fatalf("late original exit: %v", err)
	}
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
	if connection.closes.Load() != 1 {
		t.Fatal("late evidence repeated protocol cleanup")
	}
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
	select {
	case <-entered:
	case <-e.ctx.Done():
		t.Fatal(context.Cause(e.ctx))
	}
	wait, cancel := context.WithTimeout(e.ctx, 100*time.Millisecond)
	defer cancel()
	if outcome, err := e.host.Close(wait); outcome.Released || len(outcome.Pending) == 0 || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("unfinished preparation lost its owner: %+v %v", outcome, err)
	}
	if connection.closes.Load() != 0 {
		t.Fatal("cleanup overtook original preparation")
	}
	release()
	if err := <-activated; err == nil {
		t.Fatal("retiring preparation published an export")
	}
	if outcome, err := e.host.Close(e.ctx); err != nil || !outcome.Released {
		t.Fatalf("late original preparation did not join: %+v %v", outcome, err)
	}
	if connection.closes.Load() != 1 {
		t.Fatal("late preparation skipped or repeated original protocol cleanup")
	}
}
