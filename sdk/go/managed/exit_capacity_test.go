package managed_test

import (
	"bytes"
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"io"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Tangerg/frame/internal/runner"
	"github.com/Tangerg/frame/sdk/go"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	"github.com/Tangerg/frame/sdk/go/managed"
	"github.com/Tangerg/frame/sdk/go/sqlite"
	"github.com/Tangerg/frame/sdk/go/value"
)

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
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	host, err := framehost.New(t.Context(), framehost.Config{Authority: store})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if outcome, err := host.Close(ctx); !outcome.Released {
			t.Errorf("host release: %v", err)
		}
	})
	driver, err := managed.New(managed.Config{Supervisor: managed.SupervisorForTest(authority), Host: host, Source: emptyProcessProgram{}, CloseTimeout: time.Second, MaxFrameBytes: 4096, Protocol: cleanupProtocol{connection: &cleanupConnection{}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := host.RegisterDriver(driver); err != nil {
		t.Fatal(err)
	}
	plugin, err := framehost.Define(framehost.Definition{Revision: value.Hash(nil), Units: []framehost.Unit{{Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.LocalProcess}}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := host.Install(t.Context(), framehost.InstallationConfig{ID: "provider", Plugin: plugin, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	return host, store, framehost.UnitRef{InstallationID: "provider", Release: plugin.Revision(), UnitID: "main"}
}

func TestRefusedAttemptRetiresWithoutDispatchOrRecovery(t *testing.T) {
	const requestBytes = 256
	authority := &exitCapacityRunner{identity: runner.Identity{ID: "original-runner"}}
	host, store, unit := exitCapacityHost(t, requestBytes, authority)
	if _, err := host.ActivateUnit(t.Context(), "application", unit); !errors.Is(err, frame.ErrCapacity) {
		t.Fatalf("oversized attempt was not refused: %v", err)
	}
	if outcome, err := host.Close(t.Context()); !outcome.Released || err != nil {
		t.Fatalf("refused preparation kept its original instance: %+v, %v", outcome, err)
	}
	if err := host.Admission().RecoveryError(); err != nil {
		t.Fatalf("definite refusal fenced healthy admission: %v", err)
	}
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
	if _, err := host.ActivateUnit(t.Context(), "application", unit); err != nil {
		t.Fatalf("an attempt within the request budget was refused: %v", err)
	}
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
	if _, err := host.ActivateUnit(t.Context(), "application", unit); err != nil {
		t.Fatal(err)
	}
	if outcome, err := host.Close(t.Context()); !outcome.Released || err != nil {
		t.Fatalf("runner diagnostics prevented original release: released=%t error=%v", outcome.Released, err)
	}
	attempts, err := store.Attempts(t.Context())
	if err != nil || len(attempts) != 1 || attempts[0].State() != framehost.AttemptReleased || attempts[0].Proof == nil {
		t.Fatalf("original exit was not durably acknowledged: %+v %v", attempts, err)
	}
	var receipt runner.ExitReceipt
	if err := jsonv2.Unmarshal(attempts[0].Proof.Evidence, &receipt, jsonv2.RejectUnknownMembers(true)); err != nil {
		t.Fatalf("exit evidence retained non-authoritative diagnostics: %v", err)
	}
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
