package sqlite

import (
	"context"
	"database/sql/driver"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	"github.com/Tangerg/frame/sdk/go/value"
)

func TestAttemptSettlementJoinsOriginalApproval(t *testing.T) {
	for _, scenario := range []struct {
		name      string
		statement string
		after     bool
		state     framehost.CommitState
		stored    bool
	}{
		{name: "committed", state: framehost.Committed, stored: true},
		{name: "begin refused", statement: "BEGIN IMMEDIATE", state: framehost.NotCommitted},
		{name: "begin acknowledgement lost", statement: "BEGIN IMMEDIATE", after: true, state: framehost.NotCommitted},
		{name: "commit refused", statement: "COMMIT", state: framehost.NotCommitted},
		{name: "commit acknowledgement lost", statement: "COMMIT", after: true, state: framehost.CommitIndeterminate, stored: true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			store, _, _ := testStore(t)
			attempt := testAttempt(store)
			failure := errors.New("original attempt acknowledgement lost")
			var injected atomic.Bool
			inject := func(statement string) error {
				if statement == scenario.statement && injected.CompareAndSwap(false, true) {
					return failure
				}
				return nil
			}
			fault := transactionFault{beforeExec: inject}
			if scenario.after {
				fault = transactionFault{afterExec: inject}
			}
			installTransactionFault(t, store, fault)
			state, err := store.RecordAttempt(t.Context(), attempt)
			if state != scenario.state || (scenario.statement != "" && !errors.Is(err, failure)) || (scenario.statement == "" && err != nil) {
				t.Fatalf("approval conclusion: %s, %v; want %s", state, err, scenario.state)
			}
			proof := attempt.LocalExit("not-dispatched", "original creation was never dispatched")
			for range 2 {
				if err := store.SettleAttempt(t.Context(), attempt, proof); err != nil {
					t.Fatalf("original approval could not settle: %v", err)
				}
			}
			records, err := store.Attempts(t.Context())
			testcheck.NoError(t, err)
			if !scenario.stored {
				if len(records) != 0 {
					t.Errorf("refused approval gained a settlement record: %+v", records)
				}
				return
			}
			if len(records) != 1 || !records[0].ExitProven() || !reflect.DeepEqual(records[0].Proof, &proof) {
				t.Fatalf("settlement changed the original attempt or proof: %+v", records)
			}
		})
	}
}

func TestAbsentAttemptRequiresProofForTheOriginalRequest(t *testing.T) {
	store, _, _ := testStore(t)
	attempt := testAttempt(store)
	proof := attempt.LocalExit("not-dispatched", "no dispatch")
	other := proof
	other.AttemptID = "other"
	testcheck.ErrorIs(t, store.SettleAttempt(t.Context(), attempt, other), ErrConflict, "unknown attempt accepted a different execution's exit")
	if err := store.SettleAttempt(t.Context(), attempt, proof); err != nil {
		t.Fatalf("original absence was not conclusive: %v", err)
	}
}

func TestAttemptSettlementCannotReplaceOriginalRequest(t *testing.T) {
	store, _, _ := testStore(t)
	attempt := protectedAttempt(t, store)
	changed := attempt
	changed.Units = attempt.Binding().Clone().Units
	changed.Units[0].Configuration = value.Hash([]byte("different original request"))
	proof := changed.LocalExit("not-dispatched", "original creation was never dispatched")
	testcheck.ErrorIs(t, store.SettleAttempt(t.Context(), changed, proof), ErrConflict, "another original request settled this attempt")
	original, err := store.Attempt(t.Context(), attempt.ID)
	if err != nil || original.State() != framehost.AttemptApproved || original.Proof != nil {
		t.Fatalf("refused settlement advanced the original: %+v, %v", original, err)
	}
	testcheck.NoError(t, store.SettleAttempt(t.Context(), attempt, proof))
	proof.Evidence = []byte("different exit evidence")
	testcheck.ErrorIs(t, store.SettleAttempt(t.Context(), attempt, proof), ErrConflict, "settled proof was replaced")
}

func TestInterruptedAttemptApprovalKeepsOriginalSettlement(t *testing.T) {
	for _, committed := range []bool{false, true} {
		phase := "before commit"
		if committed {
			phase = "after commit"
		}
		t.Run(phase, func(t *testing.T) {
			store, _, _ := testStore(t)
			attempt := testAttempt(store)
			failure := errors.New("original attempt approval interrupted")
			var interrupted atomic.Bool
			interrupt := func(statement string) error {
				if statement == "COMMIT" && interrupted.CompareAndSwap(false, true) {
					panic(failure)
				}
				return nil
			}
			fault := transactionFault{beforeExec: interrupt}
			if committed {
				fault = transactionFault{afterExec: interrupt}
			}
			installTransactionFault(t, store, fault)
			finished := make(chan struct{})
			go func() {
				defer close(finished)
				defer func() {
					if recovered, _ := recover().(error); !errors.Is(recovered, failure) {
						t.Errorf("original panic changed: %v", recovered)
					}
				}()
				_, err := store.RecordAttempt(t.Context(), attempt)
				t.Errorf("interrupted approval returned: %v", err)
			}()
			<-finished
			testcheck.NoError(t, store.SettleAttempt(t.Context(), attempt, attempt.LocalExit("not-dispatched", "original creation was never dispatched")))
			records, err := store.Attempts(t.Context())
			if err != nil || !interrupted.Load() || len(records) > 1 || (len(records) == 1) != committed {
				t.Fatalf("interruption lost the original outcome: %+v, %v", records, err)
			}
			if committed && !records[0].ExitProven() {
				t.Fatalf("original committed approval stayed unresolved: %+v", records)
			}
		})
	}
}

func TestAttemptRefusalCreatesNoProtection(t *testing.T) {
	admission := framehost.NewAdmission()
	config := testConfig(filepath.Join(t.TempDir(), "state.sqlite"), admission)
	config.MaxRequestBytes = 1
	store, err := Open(t.Context(), config)
	testcheck.NoError(t, err)
	t.Cleanup(func() { testcheck.Check(t, store.Close()) })
	attempt := testAttempt(store)
	state, err := store.RecordAttempt(t.Context(), attempt)
	if state != framehost.NotCommitted || !errors.Is(err, frame.ErrCapacity) {
		t.Fatalf("oversized attempt conclusion: %s, %v", state, err)
	}
	if admission.RecoveryError() != nil {
		t.Fatalf("capacity refusal fenced healthy admission: %v", admission.RecoveryError())
	}
	records, err := store.Attempts(t.Context())
	if err != nil || len(records) != 0 {
		t.Fatalf("refused attempt gained protection: %+v, %v", records, err)
	}
}

func TestAcknowledgingExitDoesNotRewriteOriginalEvidence(t *testing.T) {
	store, _, _ := testStore(t)
	attempt := protectedAttempt(t, store)
	proof := attempt.LocalExit("not-started", "original did not start")
	testcheck.NoError(t, store.AcceptExit(t.Context(), proof))
	if _, err := store.db.ExecContext(t.Context(), `CREATE TRIGGER original_exit_is_final
		BEFORE UPDATE OF proof ON frame_attempts WHEN OLD.proof IS NOT NULL
		BEGIN SELECT RAISE(ABORT,'original exit proof was rewritten'); END`); err != nil {
		t.Fatal(err)
	}
	testcheck.NoError(t, store.ReleaseAttempt(t.Context(), proof))
	record, err := store.Attempt(t.Context(), attempt.ID)
	if err != nil || record.State() != framehost.AttemptReleased || !record.ExitProven() {
		t.Fatalf("acknowledged exit = %+v, %v", record, err)
	}
}

func TestRefusedUseApprovalDoesNotCreateSettlementOrRecovery(t *testing.T) {
	admission := framehost.NewAdmission()
	config := testConfig(filepath.Join(t.TempDir(), "state.sqlite"), admission)
	config.MaxRequestBytes = 512
	store, err := Open(t.Context(), config)
	testcheck.NoError(t, err)
	t.Cleanup(func() { testcheck.Check(t, store.Close()) })
	host, err := framehost.New(t.Context(), framehost.Config{Authority: store})
	testcheck.NoError(t, err)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if outcome, err := host.Close(ctx); !outcome.Released || err != nil {
			t.Errorf("host close: %+v, %v", outcome, err)
		}
	})
	plugin, err := framehost.Define(framehost.Definition{Revision: value.Hash([]byte("approval refusal")), Units: []framehost.Unit{{
		Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo},
		Setup:       func(context.Context, framehost.Setup) ([]framehost.ExportValue, error) { return nil, nil },
	}}})
	testcheck.NoError(t, err)
	installed, err := host.Install(t.Context(), framehost.InstallationConfig{ID: "provider", Plugin: plugin, Enabled: true})
	testcheck.NoError(t, err)
	scope, err := admission.OpenScope(t.Context(), "caller")
	testcheck.NoError(t, err)
	var settlementReads atomic.Int64
	installTransactionFault(t, store, transactionFault{queryRows: func(_ context.Context, query string, rows driver.Rows) driver.Rows {
		if strings.Contains(query, "frame_use_approvals") {
			settlementReads.Add(1)
		}
		return rows
	}})
	owner := frame.NewLifetime(context.Background())
	use, err := host.AcquireUnit(t.Context(), "realm", installed.Unit("main"), framehost.UseConfig{Owner: owner, Scope: scope, ExecutionID: "execution"})
	if !errors.Is(err, frame.ErrCapacity) || use.Valid() {
		t.Fatalf("oversized approval was not refused: use=%v, err=%v", use.Valid(), err)
	}
	if outcome, err := owner.Close(t.Context()); !outcome.Released || err != nil {
		t.Fatalf("refused borrow did not retire: %+v, %v", outcome, err)
	}
	if settlementReads.Load() != 0 {
		t.Errorf("definite refusal required compensating settlement reads: %d", settlementReads.Load())
	}
	if err := admission.RecoveryError(); err != nil {
		t.Errorf("definite refusal fenced healthy admission: %v", err)
	}
	localOwner := frame.NewLifetime(context.Background())
	defer localOwner.Close(context.Background())
	local, err := host.AcquireUnit(t.Context(), "realm", installed.Unit("main"), framehost.UseConfig{Owner: localOwner, Scope: scope})
	if err != nil {
		t.Fatalf("definite refusal blocked subsequent local work: %v", err)
	}
	if outcome, err := local.Close(t.Context()); !outcome.Released || err != nil {
		t.Fatalf("local close: %+v, %v", outcome, err)
	}
}

func TestUseApprovalReportsOriginalTransactionConclusion(t *testing.T) {
	for _, scenario := range []struct {
		name      string
		statement string
		after     bool
		state     framehost.CommitState
		stored    bool
	}{
		{name: "committed", state: framehost.Committed, stored: true},
		{name: "begin refused", statement: "BEGIN IMMEDIATE", state: framehost.NotCommitted},
		{name: "begin acknowledgement lost", statement: "BEGIN IMMEDIATE", after: true, state: framehost.NotCommitted},
		{name: "insert refused", statement: "INSERT INTO frame_use_approvals", state: framehost.NotCommitted},
		{name: "commit refused", statement: "COMMIT", state: framehost.NotCommitted},
		{name: "commit acknowledgement lost", statement: "COMMIT", after: true, state: framehost.CommitIndeterminate, stored: true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			store, _, admission := testStore(t)
			attempt := protectedAttempt(t, store)
			approval := framehost.UseApproval{ID: "original-use", ExecutionID: attempt.ID, Realm: framehost.RealmID(attempt.Realm), Scope: "scope", ScopeGeneration: 1, Epoch: store.Epoch(), Binding: attempt.Binding()}
			failure := errors.New("original approval statement failed")
			var injected atomic.Bool
			inject := func(statement string) error {
				if scenario.statement != "" && strings.HasPrefix(statement, scenario.statement) && injected.CompareAndSwap(false, true) {
					return failure
				}
				return nil
			}
			fault := transactionFault{beforeExec: inject}
			if scenario.after {
				fault = transactionFault{afterExec: inject}
			}
			installTransactionFault(t, store, fault)
			var state framehost.CommitState
			err := admission.Admit(t.Context(), func(ctx context.Context) error {
				var err error
				state, err = store.ApproveUse(ctx, approval)
				return err
			})
			if state != scenario.state || (scenario.statement != "" && !errors.Is(err, failure)) || (scenario.statement == "" && err != nil) {
				t.Fatalf("original commit conclusion=%s, error=%v; want %s", state, err, scenario.state)
			}
			if recovery := admission.RecoveryError(); (recovery != nil) != (state == framehost.CommitIndeterminate) {
				t.Errorf("recovery disagrees with original transaction evidence: state=%s recovery=%v", state, recovery)
			}
			records, err := store.Uses(t.Context())
			testcheck.NoError(t, err)
			if (len(records) == 1) != scenario.stored || len(records) > 1 {
				t.Fatalf("original approval records=%+v, want stored=%v", records, scenario.stored)
			}
			if scenario.stored && records[0].Approval.ID != approval.ID {
				t.Fatalf("commit changed the original approval: %+v", records[0])
			}
		})
	}
}

func TestUseApprovalSettlementMatchesOriginalCommit(t *testing.T) {
	for _, committed := range []bool{false, true} {
		name := "rolled back"
		if committed {
			name = "committed acknowledgement lost"
		}
		t.Run(name, func(t *testing.T) {
			store, _, admission := testStore(t)
			host, err := framehost.New(t.Context(), framehost.Config{Authority: store})
			testcheck.NoError(t, err)
			contract, err := framehost.NewContract[string]("original.value", "1")
			testcheck.NoError(t, err)
			testcheck.NoError(t, host.Register(contract))
			plugin, err := framehost.Define(framehost.Definition{Revision: value.Hash([]byte("original")), Units: []framehost.Unit{{
				Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo, Exports: []framehost.ExportDeclaration{{Name: "value", Contract: contract.Ref()}}},
				Setup: func(context.Context, framehost.Setup) ([]framehost.ExportValue, error) {
					return []framehost.ExportValue{framehost.Export("value", contract).Value("original")}, nil
				},
			}}})
			testcheck.NoError(t, err)
			_, err = host.Install(t.Context(), framehost.InstallationConfig{ID: "original-provider", Plugin: plugin, Enabled: true})
			testcheck.NoError(t, err)
			const realm framehost.RealmID = "original-realm"
			root := framehost.ExportRef{InstallationID: "original-provider", Release: plugin.Revision(), UnitID: "main", Export: "value", Contract: contract.Ref()}
			_, err = host.ActivateIn(t.Context(), realm, root)
			testcheck.NoError(t, err)
			plan, err := host.PlanWith(t.Context(), realm, nil, root)
			testcheck.NoError(t, err)
			scope, err := admission.OpenScope(t.Context(), "original-scope")
			testcheck.NoError(t, err)
			owner := frame.NewLifetime(context.Background())
			ackLost := errors.New("test: sqlite committed but acknowledgement was lost")
			var injected atomic.Bool
			inject := func(statement string) error {
				if statement == "COMMIT" && injected.CompareAndSwap(false, true) {
					return ackLost
				}
				return nil
			}
			fault := transactionFault{}
			var approvalReads atomic.Int64
			fault.queryRows = func(_ context.Context, query string, rows driver.Rows) driver.Rows {
				if strings.Contains(query, "frame_use_approvals") {
					approvalReads.Add(1)
				}
				return rows
			}
			if committed {
				fault.afterExec = inject
			} else {
				fault.beforeExec = inject
			}
			installTransactionFault(t, store, fault)
			use, acquireErr := host.Acquire(t.Context(), plan, framehost.UseConfig{Owner: owner, Scope: scope, ExecutionID: "original-execution"})
			if use.Valid() || !errors.Is(acquireErr, ackLost) {
				t.Fatalf("fault did not affect the intended approval: use=%v err=%v", use, acquireErr)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			ownerOutcome, ownerErr := owner.Close(ctx)
			hostOutcome, hostErr := host.Close(ctx)
			reads := int64(1)
			if committed {
				reads++
			}
			if approvalReads.Load() != reads {
				t.Errorf("approval required %d reads, want %d", approvalReads.Load(), reads)
			}
			records, err := store.Uses(ctx)
			testcheck.NoError(t, err)
			if !ownerOutcome.Released || ownerErr != nil || !hostOutcome.Released || hostErr != nil {
				t.Fatalf("original settlement did not conclude: owner=%+v (%v), host=%+v (%v)", ownerOutcome, ownerErr, hostOutcome, hostErr)
			}
			if !committed {
				if len(records) != 0 {
					t.Fatalf("rolled back approval gained a durable record: %+v", records)
				}
				return
			}
			if len(records) != 1 || !records[0].Released() || records[0].Proof == nil || records[0].Proof.Host == nil || records[0].Proof.Host.CloseID == 0 {
				t.Fatalf("committed approval lost its original settlement: %+v", records)
			}
		})
	}
}
