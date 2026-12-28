package sqlite

import (
	"bufio"
	"bytes"
	"context"
	"database/sql/driver"
	jsonv1 "encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Tangerg/frame/internal/testcheck"
	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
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
				testcheck.ErrorIs(t, store.SettleAttempt(t.Context(), attempt, proof), nil, "original approval could not settle")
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
	testcheck.ErrorIs(t, store.SettleAttempt(t.Context(), attempt, other), frame.ErrInvalid, "unknown attempt accepted a different execution's exit")
	testcheck.ErrorIs(t, store.SettleAttempt(t.Context(), attempt, proof), nil, "original absence was not conclusive")
}

func TestAttemptSettlementCannotReplaceOriginalRequest(t *testing.T) {
	store, _, _ := testStore(t)
	attempt := protectedAttempt(t, store)
	changed := attempt
	changed.Units = attempt.Binding().Clone().Units
	changed.Units[0].Configuration = framevalue.Hash([]byte("different original request"))
	proof := changed.LocalExit("not-dispatched", "original creation was never dispatched")
	testcheck.ErrorIs(t, store.SettleAttempt(t.Context(), changed, proof), ErrConflict, "another original request settled this attempt")
	original, err := store.Attempt(t.Context(), attempt.ID)
	if err != nil || original.State() != framehost.AttemptApproved || original.Proof != nil {
		t.Fatalf("refused settlement advanced the original: %+v, %v", original, err)
	}
	testcheck.NoError(t, store.SettleAttempt(t.Context(), attempt, proof))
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

func TestFirstExitProofStandsWhileItsHandoffAdvances(t *testing.T) {
	store, _, _ := testStore(t)
	attempt := protectedAttempt(t, store)
	first := attempt.LocalExit("not-started", "original did not start")
	later := attempt.LocalExit("not-started", "another witness of the same exit")
	complete := func(ctx context.Context, proof framehost.ExitProof) error {
		return store.SettleAttempt(ctx, attempt, proof)
	}
	for _, step := range []struct {
		settle func(context.Context, framehost.ExitProof) error
		proof  framehost.ExitProof
		state  framehost.AttemptState
	}{
		{store.AcceptExit, first, framehost.AttemptHandoff},
		{store.AcceptExit, later, framehost.AttemptHandoff},
		{complete, later, framehost.AttemptReleased},
		{store.AcceptExit, first, framehost.AttemptReleased},
	} {
		testcheck.NoError(t, step.settle(t.Context(), step.proof))
		record, err := store.Attempt(t.Context(), attempt.ID)
		if err != nil || record.State() != step.state || !reflect.DeepEqual(record.Proof, &first) {
			t.Fatalf("exit = %+v, %v; want %s with its first proof", record, err, step.state)
		}
	}
}

func TestFirstReleaseProofOfAUseStands(t *testing.T) {
	store, _, admission := testStore(t)
	attempt := protectedAttempt(t, store)
	approval := framehost.UseApproval{
		ID: "original-use", ExecutionID: attempt.ID, Realm: framehost.RealmID(attempt.Realm), Scope: attempt.Scope,
		ScopeGeneration: attempt.ScopeGeneration, Epoch: store.Epoch(), Binding: attempt.Binding(),
	}
	testcheck.NoError(t, admission.Admit(t.Context(), func(ctx context.Context) error {
		_, err := store.ApproveUse(ctx, approval)
		return err
	}))
	first := frame.ReleaseProof{CloseID: 1}
	for _, proof := range []frame.ReleaseProof{first, {CloseID: 2}} {
		testcheck.NoError(t, store.SettleUse(t.Context(), approval, proof))
		record, err := store.Use(t.Context(), approval.ID)
		if err != nil || !reflect.DeepEqual(record.Proof, &UseProof{Host: &first}) {
			t.Fatalf("release = %+v, %v; want its first proof", record, err)
		}
	}
}

func TestAttemptReadFromTheStoreSettlesItsOriginalRequest(t *testing.T) {
	store, _, _ := testStore(t)
	attempt := dependentAttempt(t, store)
	_, err := store.RecordAttempt(t.Context(), attempt)
	testcheck.NoError(t, err)
	pending, err := store.PendingAttempts(t.Context())
	if err != nil || len(pending) != 1 {
		t.Fatalf("approved attempt is not pending: %+v, %v", pending, err)
	}
	restored := pending[0].Attempt
	testcheck.NoError(t, store.SettleAttempt(t.Context(), restored, restored.LocalExit("not-started", "original did not start")))
	if record, err := store.Attempt(t.Context(), attempt.ID); err != nil || record.State() != framehost.AttemptReleased {
		t.Fatalf("restored attempt stayed protected: %+v, %v", record, err)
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
	plugin, err := frame.Define(frame.Definition{Revision: framevalue.Hash([]byte("approval refusal")), Units: []frame.Unit{{
		Declaration: frame.UnitDeclaration{ID: "main", Profile: frame.NativeGo},
		Setup:       func(context.Context, frame.Setup) ([]frame.ExportValue, error) { return nil, nil },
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
	plan, err := host.Plan(t.Context(), framehost.PlanRequest{Realm: "realm", UnitRoots: []frame.UnitRef{installed.Unit("main")}})
	testcheck.NoError(t, err)
	owner := frame.NewLifetime(context.Background())
	use, err := host.Acquire(t.Context(), plan, framehost.UseConfig{Owner: owner, Scope: scope, ExecutionID: "execution"})
	if !errors.Is(err, frame.ErrCapacity) || use.Valid() {
		t.Fatalf("oversized approval was not refused: use=%v, err=%v", use.Valid(), err)
	}
	if outcome, err := owner.Close(t.Context()); !outcome.Released || err != nil {
		t.Fatalf("refused borrow did not retire: %+v, %v", outcome, err)
	}
	testcheck.Equal(t, settlementReads.Load(), 0, "definite refusal required compensating settlement reads")
	testcheck.ErrorIs(t, admission.RecoveryError(), nil, "definite refusal fenced healthy admission")
	localOwner := frame.NewLifetime(context.Background())
	defer localOwner.Close(context.Background())
	local, err := host.Acquire(t.Context(), plan, framehost.UseConfig{Owner: localOwner, Scope: scope})
	testcheck.ErrorIs(t, err, nil, "definite refusal blocked subsequent local work")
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
		{name: "insert refused", statement: "INSERT INTO frame_use_approvals", state: framehost.NotCommitted},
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
			contract, err := frame.NewContract[string]("original.value", "1")
			testcheck.NoError(t, err)
			testcheck.NoError(t, host.Register(contract))
			plugin, err := frame.Define(frame.Definition{Revision: framevalue.Hash([]byte("original")), Units: []frame.Unit{{
				Declaration: frame.UnitDeclaration{ID: "main", Profile: frame.NativeGo, Exports: []frame.ExportDeclaration{{Name: "value", Contract: contract.Ref()}}},
				Setup: func(context.Context, frame.Setup) ([]frame.ExportValue, error) {
					return []frame.ExportValue{frame.Export("value", contract).Value("original")}, nil
				},
			}}})
			testcheck.NoError(t, err)
			_, err = host.Install(t.Context(), framehost.InstallationConfig{ID: "original-provider", Plugin: plugin, Enabled: true})
			testcheck.NoError(t, err)
			const realm framehost.RealmID = "original-realm"
			root := frame.ExportRef{InstallationID: "original-provider", Release: plugin.Revision(), UnitID: "main", Export: "value", Contract: contract.Ref()}
			plan, err := host.Plan(t.Context(), framehost.PlanRequest{Realm: realm, Roots: []frame.ExportRef{root}})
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

var errParentFinal = errors.New("jobs: parent is final")

type childAcceptanceFixture struct {
	store     Store
	owner     Owner
	admission framehost.Admission
	host      framehost.Host
	parent    frame.ExportRef
	child     frame.ExportRef
	contract  frame.Contract[func() string]
	calls     atomic.Int64
}

func childAcceptanceConfig(path string, admission framehost.Admission) Config {
	return Config{Path: path, Admission: admission, Owners: []OwnerSchema{{
		ID: "jobs",
		Statements: []string{
			`CREATE TABLE parent_jobs (id TEXT PRIMARY KEY, active INTEGER NOT NULL, binding BLOB NOT NULL)`,
			`CREATE TABLE child_jobs (id TEXT PRIMARY KEY, operation TEXT UNIQUE NOT NULL, parent TEXT NOT NULL REFERENCES parent_jobs(id), active INTEGER NOT NULL, binding BLOB NOT NULL)`,
		},
		References: func(ctx context.Context, tx Reader, installation frame.InstallationID) ([]framevalue.Digest, error) {
			rows, err := tx.QueryContext(ctx, `SELECT binding FROM parent_jobs WHERE active=1 UNION ALL SELECT binding FROM child_jobs WHERE active=1`)
			if err != nil {
				return nil, err
			}
			defer rows.Close()
			var retained []framevalue.Digest
			for rows.Next() {
				var encoded []byte
				if err := rows.Scan(&encoded); err != nil {
					return nil, err
				}
				binding, err := framehost.ParseBinding(encoded)
				if err != nil {
					return nil, err
				}
				for _, dependency := range binding.Dependencies() {
					if dependency.InstallationID == installation {
						retained = append(retained, dependency.Release)
					}
				}
			}
			return retained, rows.Err()
		},
	}}}
}

func openChildAcceptance(t *testing.T, path string, initialize bool) *childAcceptanceFixture {
	t.Helper()
	f := &childAcceptanceFixture{admission: framehost.NewAdmission()}
	var err error
	f.store, err = Open(t.Context(), childAcceptanceConfig(path, f.admission))
	if err != nil {
		t.Fatal(errors.Join(err, f.store.Close()))
	}
	t.Cleanup(func() { testcheck.Check(t, f.store.Close()) })
	f.owner, err = f.store.Owner("jobs")
	testcheck.NoError(t, err)
	testcheck.NoError(t, f.admission.RegisterUseOwner(f.owner.UseOwner()))
	if !initialize {
		testcheck.NoError(t, f.owner.RecoverPrepared(t.Context()))
		testcheck.NoError(t, f.admission.Recover(t.Context(), func(context.Context) error {
			_, err := f.owner.Held(t.Context(), "child-provider")
			return err
		}))
	}
	f.host, err = framehost.New(t.Context(), framehost.Config{Authority: f.admission, ReadAcceptedBinding: func(ctx context.Context, id string, _ framehost.ScopeGrant) (framehost.BindingSnapshot, error) {
		var data []byte
		if err := f.store.Read(ctx, func(tx Reader) error {
			return tx.QueryRowContext(ctx, "SELECT binding FROM child_jobs WHERE operation=? AND active=1", id).Scan(&data)
		}); err != nil {
			return framehost.BindingSnapshot{}, err
		}
		return framehost.ParseBinding(data)
	}})
	testcheck.NoError(t, err)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		outcome, err := f.host.Close(ctx)
		if err != nil || !outcome.Released {
			t.Errorf("close consumer Host: %+v, %v", outcome, err)
		}
	})
	f.contract, err = frame.NewContract[func() string]("jobs.run", "1")
	testcheck.NoError(t, err)
	testcheck.NoError(t, f.host.Register(f.contract))
	for _, id := range []frame.InstallationID{"parent-provider", "child-provider"} {
		plugin, err := frame.Define(frame.Definition{Revision: framevalue.Hash([]byte(id)), Units: []frame.Unit{{
			Declaration: frame.UnitDeclaration{ID: "main", Profile: frame.NativeGo, Exports: []frame.ExportDeclaration{{Name: "run", Contract: f.contract.Ref()}}},
			Setup: func(context.Context, frame.Setup) ([]frame.ExportValue, error) {
				return []frame.ExportValue{frame.Export("run", f.contract).Value(func() string { f.calls.Add(1); return string(id) })}, nil
			},
		}}})
		testcheck.NoError(t, err)
		_, err = f.host.Install(t.Context(), framehost.InstallationConfig{ID: id, Plugin: plugin, Enabled: true})
		testcheck.NoError(t, err)
		root := frame.ExportRef{InstallationID: id, Release: plugin.Revision(), UnitID: "main", Export: "run", Contract: f.contract.Ref()}
		if id == "parent-provider" {
			f.parent = root
		} else {
			f.child = root
		}
	}
	if initialize {
		request := []byte("open-parent")
		id := f.prepare(t, request)
		plan := f.plan(t, f.parent)
		settlement, err := f.owner.Commit(t.Context(), id, request, func(ctx context.Context, tx Executor) ([]byte, error) {
			binding, err := f.host.ValidatePlanUnder(ctx, plan)
			if err != nil {
				return nil, err
			}
			encoded, err := binding.Canonical()
			if err != nil {
				return nil, err
			}
			_, err = tx.ExecContext(ctx, `INSERT INTO parent_jobs VALUES('parent',1,?)`, encoded.Bytes())
			return []byte("parent"), err
		})
		if err != nil || settlement.State != framehost.Committed {
			t.Fatalf("initialize parent: %+v, %v", settlement, err)
		}
	}
	return f
}

func (f *childAcceptanceFixture) prepare(t *testing.T, request []byte) SubmissionID {
	t.Helper()
	id, err := f.owner.Prepare(t.Context(), request)
	testcheck.NoError(t, err)
	return id
}

func (f *childAcceptanceFixture) plan(t *testing.T, root frame.ExportRef) framehost.BindingPlan {
	t.Helper()
	plan, err := f.host.Plan(t.Context(), framehost.PlanRequest{Roots: []frame.ExportRef{root}})
	testcheck.NoError(t, err)
	return plan
}

func (f *childAcceptanceFixture) accept(plan framehost.BindingPlan, operation string) func(context.Context, Executor) ([]byte, error) {
	return func(ctx context.Context, tx Executor) ([]byte, error) {
		var active int
		if err := tx.QueryRowContext(ctx, `SELECT active FROM parent_jobs WHERE id='parent'`).Scan(&active); err != nil {
			return nil, err
		}
		if active != 1 {
			return nil, errParentFinal
		}
		binding, err := f.host.ValidatePlanUnder(ctx, plan)
		if err != nil {
			return nil, err
		}
		encoded, err := binding.Canonical()
		if err != nil {
			return nil, err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO child_jobs VALUES('child',?,'parent',1,?)`, operation, encoded.Bytes())
		return []byte(operation), err
	}
}

func finishChildParent(ctx context.Context, tx Executor) ([]byte, error) {
	_, err := tx.ExecContext(ctx, `UPDATE parent_jobs SET active=0 WHERE id='parent'`)
	return []byte("parent is final"), err
}

func (f *childAcceptanceFixture) childBinding(t *testing.T) (string, framehost.BindingSnapshot) {
	t.Helper()
	var operation string
	var encoded []byte
	testcheck.NoError(t, f.store.Read(t.Context(), func(tx Reader) error {
		return tx.QueryRowContext(t.Context(), `SELECT operation,binding FROM child_jobs WHERE id='child'`).Scan(&operation, &encoded)
	}))
	binding, err := framehost.ParseBinding(encoded)
	testcheck.NoError(t, err)
	return operation, binding
}

func TestDurableChildAcceptanceAndParentFinalizationShareOneAdmission(t *testing.T) {
	for _, first := range []string{"child", "parent"} {
		t.Run(first+" wins", func(t *testing.T) {
			f := openChildAcceptance(t, filepath.Join(t.TempDir(), "jobs.db"), true)
			childRequest, parentRequest := []byte("child-operation"), []byte("finish-parent")
			childID, parentID := f.prepare(t, childRequest), f.prepare(t, parentRequest)
			childMutation := f.accept(f.plan(t, f.child), string(childRequest))
			entered, release := make(chan struct{}), make(chan struct{})
			resume := sync.OnceFunc(func() { close(release) })
			defer resume()
			block := func(mutation func(context.Context, Executor) ([]byte, error)) func(context.Context, Executor) ([]byte, error) {
				return func(ctx context.Context, tx Executor) ([]byte, error) {
					evidence, err := mutation(ctx, tx)
					close(entered)
					select {
					case <-release:
						return evidence, err
					case <-ctx.Done():
						return nil, ctx.Err()
					}
				}
			}
			type result struct {
				settlement Settlement
				err        error
			}
			childDone, parentDone := make(chan result, 1), make(chan result, 1)
			commitChild := func(mutation func(context.Context, Executor) ([]byte, error)) {
				settlement, err := f.owner.Commit(t.Context(), childID, childRequest, mutation)
				childDone <- result{settlement, err}
			}
			commitParent := func(mutation func(context.Context, Executor) ([]byte, error)) {
				settlement, err := f.owner.Commit(t.Context(), parentID, parentRequest, mutation)
				parentDone <- result{settlement, err}
			}
			if first == "child" {
				go commitChild(block(childMutation))
			} else {
				go commitParent(block(finishChildParent))
			}
			<-entered
			if first == "child" {
				go commitParent(finishChildParent)
			} else {
				go commitChild(childMutation)
			}
			testcheck.Equal(t, f.calls.Load(), 0, "a business effect ran before its durable acceptance")
			resume()
			parentResult, childResult := <-parentDone, <-childDone
			if parentResult.err != nil || parentResult.settlement.State != framehost.Committed {
				t.Fatalf("parent finalization: %+v", parentResult)
			}
			if first == "child" {
				if childResult.err != nil || childResult.settlement.State != framehost.Committed {
					t.Fatalf("original child acceptance: %+v", childResult)
				}
				operation, binding := f.childBinding(t)
				if operation != string(childRequest) || len(binding.Roots) != 1 || binding.Roots[0] != f.child {
					t.Fatalf("child lost its original operation or binding: %q, %+v", operation, binding)
				}
				testcheck.ErrorIs(t, f.host.Uninstall(t.Context(), f.child.InstallationID, nil), framehost.ErrInUse, "parent finalization discarded child retention")
			} else {
				if !errors.Is(childResult.err, errParentFinal) || childResult.settlement.State != framehost.NotCommitted {
					t.Fatalf("child bypassed final parent precondition: %+v", childResult)
				}
				var children int
				if err := f.store.Read(t.Context(), func(tx Reader) error {
					return tx.QueryRowContext(t.Context(), `SELECT count(*) FROM child_jobs`).Scan(&children)
				}); err != nil || children != 0 {
					t.Fatalf("rejected child survived: %d, %v", children, err)
				}
				testcheck.ErrorIs(t, f.host.Uninstall(t.Context(), f.child.InstallationID, nil), nil, "rejected child invented retention")
			}
			testcheck.ErrorIs(t, f.host.Uninstall(t.Context(), f.parent.InstallationID, nil), nil, "final parent retained its own provider")
		})
	}
}

func TestCommittedChildSurvivesParentUseClosureWithoutAutomaticDispatch(t *testing.T) {
	f := openChildAcceptance(t, filepath.Join(t.TempDir(), "jobs.db"), true)
	caller := frame.NewLifetime(context.Background())
	t.Cleanup(func() { _, _ = caller.Close(context.Background()) })
	scope, err := f.admission.OpenScope(t.Context(), "parent-execution")
	testcheck.NoError(t, err)
	parentUse, err := f.host.Acquire(t.Context(), f.plan(t, f.parent), framehost.UseConfig{Owner: caller, Scope: scope})
	testcheck.NoError(t, err)
	request := []byte("child-after-parent-use")
	id := f.prepare(t, request)
	plan := f.plan(t, f.child)
	var lost atomic.Bool
	installTransactionFault(t, f.store, transactionFault{afterExec: func(query string) error {
		if query == "COMMIT" && lost.CompareAndSwap(false, true) {
			parentUse.Lifetime().BeginClose(errors.New("parent execution ended"))
			return errors.New("child commit response was lost")
		}
		return nil
	}})
	settlement, err := f.owner.Commit(t.Context(), id, request, f.accept(plan, string(request)))
	if err != nil || settlement.State != framehost.Committed || !lost.Load() {
		t.Fatalf("original accepted child was not settled: %+v, %v", settlement, err)
	}
	if outcome, err := parentUse.Close(t.Context()); err != nil || !outcome.Released {
		t.Fatalf("parent Use did not finish its original close: %+v, %v", outcome, err)
	}
	if childUse, err := f.host.AcquireChild(t.Context(), parentUse, plan); !errors.Is(err, frame.ErrClosed) || childUse.Valid() {
		t.Fatalf("closed parent dispatched a late child: %v, %v", childUse, err)
	}
	finishRequest := []byte("finish-after-execution")
	_, err = f.owner.Commit(t.Context(), f.prepare(t, finishRequest), finishRequest, finishChildParent)
	testcheck.NoError(t, err)
	testcheck.ErrorIs(t, f.host.Uninstall(t.Context(), f.child.InstallationID, nil), framehost.ErrInUse, "parent Use closure erased durable child acceptance")
	operation, binding := f.childBinding(t)
	if operation != string(request) || len(binding.Roots) != 1 || binding.Roots[0] != f.child || f.calls.Load() != 0 {
		t.Fatalf("accepted child changed or was automatically dispatched: %q, %+v, calls=%d", operation, binding, f.calls.Load())
	}
	repeated, err := f.owner.Commit(t.Context(), id, request, func(context.Context, Executor) ([]byte, error) {
		t.Fatal("observing accepted child replayed its mutation")
		return nil, nil
	})
	if err != nil || repeated.State != framehost.Committed || string(repeated.Evidence) != string(request) {
		t.Fatalf("child acceptance was rewritten after parent exit: %+v, %v", repeated, err)
	}
}

type childCommitCut struct {
	Phase   string       `json:"phase"`
	ID      SubmissionID `json:"id"`
	Calls   int64        `json:"calls"`
	Unknown bool         `json:"unknown"`
}

func TestDurableChildCrashRecoveryUsesOriginalAcceptanceAndOperation(t *testing.T) {
	for _, phase := range []string{"before-commit", "commit-unconfirmed", "committed-before-response"} {
		t.Run(phase, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "jobs.db")
			command := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestDurableChildCommitCutProcess$")
			command.Env = append(os.Environ(), "FRAME_CHILD_CUT="+phase, "FRAME_CHILD_PATH="+path)
			stdout, err := command.StdoutPipe()
			testcheck.NoError(t, err)
			stdin, err := command.StdinPipe()
			testcheck.NoError(t, err)
			var stderr bytes.Buffer
			command.Stderr = &stderr
			testcheck.NoError(t, command.Start())
			kill := sync.OnceFunc(func() {
				if err := command.Process.Kill(); err != nil {
					t.Errorf("kill original child admission owner: %v", err)
				}
				if err := command.Wait(); err == nil {
					t.Error("child admission owner did not crash")
				}
				_ = stdin.Close()
			})
			t.Cleanup(kill)
			var cut childCommitCut
			if err := jsonv1.NewDecoder(bufio.NewReader(stdout)).Decode(&cut); err != nil {
				kill()
				t.Fatalf("child commit cut not reached: %v; stderr=%s", err, stderr.String())
			}
			if cut.Phase != phase || cut.Calls != 0 || phase == "commit-unconfirmed" && !cut.Unknown {
				t.Fatalf("child dispatched or did not reach its original boundary: %+v", cut)
			}
			kill()
			f := openChildAcceptance(t, path, false)
			request := []byte("durable-child:" + phase)
			settlement, err := f.owner.Commit(t.Context(), cut.ID, request, func(context.Context, Executor) ([]byte, error) {
				t.Fatal("recovery replayed the original child submission")
				return nil, nil
			})
			testcheck.NoError(t, err)
			if phase != "committed-before-response" {
				if settlement.State != framehost.NotCommitted {
					t.Fatalf("uncommitted child became accepted: %+v", settlement)
				}
				var children int
				if err := f.store.Read(t.Context(), func(tx Reader) error {
					return tx.QueryRowContext(t.Context(), `SELECT count(*) FROM child_jobs`).Scan(&children)
				}); err != nil || children != 0 {
					t.Fatalf("unfinished child survived recovery: %d, %v", children, err)
				}
				testcheck.Equal(t, f.calls.Load(), 0, "unaccepted child was dispatched during recovery")
				return
			}
			operation, binding := f.childBinding(t)
			if settlement.State != framehost.Committed || operation != string(request) || string(settlement.Evidence) != operation || len(binding.Roots) != 1 || binding.Roots[0] != f.child {
				t.Fatalf("committed child lost its original evidence: %+v; operation=%q binding=%+v", settlement, operation, binding)
			}
			testcheck.ErrorIs(t, f.host.Uninstall(t.Context(), f.child.InstallationID, nil), framehost.ErrInUse, "recovered child lost durable retention")
			caller := frame.NewLifetime(context.Background())
			t.Cleanup(func() { _, _ = caller.Close(context.Background()) })
			scope, err := f.admission.OpenScope(t.Context(), "explicit-child-recovery")
			testcheck.NoError(t, err)
			use, err := f.host.AcquireRecord(t.Context(), "", operation, framehost.UseConfig{Owner: caller, Scope: scope})
			testcheck.NoError(t, err)
			testcheck.NoError(t, framehost.BorrowExport(t.Context(), use, binding.Roots[0], func(_ context.Context, run func() string) error {
				testcheck.Equal(t, run(), "child-provider", "recovery invoked another provider")
				return nil
			}))
			if f.calls.Load() != 1 {
				t.Fatalf("explicit original child dispatch count=%d", f.calls.Load())
			}
		})
	}
}

func TestDurableChildCommitCutProcess(t *testing.T) {
	phase := os.Getenv("FRAME_CHILD_CUT")
	if phase == "" {
		return
	}
	f := openChildAcceptance(t, os.Getenv("FRAME_CHILD_PATH"), true)
	request := []byte("durable-child:" + phase)
	id := f.prepare(t, request)
	plan := f.plan(t, f.child)
	cut := childCommitCut{Phase: phase, ID: id}
	pause := func() {
		cut.Calls = f.calls.Load()
		testcheck.NoError(t, jsonv1.NewEncoder(os.Stdout).Encode(cut))
		_, _ = io.Copy(io.Discard, os.Stdin)
		t.Fatal("parent did not kill the original child commit at its declared cut")
	}
	installTransactionFault(t, f.store, transactionFault{
		beforeExec: func(query string) error {
			if phase == "before-commit" && query == "COMMIT" {
				pause()
			}
			if phase == "commit-unconfirmed" && (query == "COMMIT" || query == "ROLLBACK") {
				return errors.New("child transaction conclusion is unavailable")
			}
			return nil
		},
		afterExec: func(query string) error {
			if phase == "committed-before-response" && query == "COMMIT" {
				pause()
			}
			return nil
		},
	})
	settlement, err := f.owner.Commit(t.Context(), id, request, f.accept(plan, string(request)))
	if phase == "commit-unconfirmed" && errors.Is(err, ErrIndeterminate) && settlement.State == framehost.CommitIndeterminate && errors.Is(f.admission.RecoveryError(), framehost.ErrRecoveryRequired) {
		cut.Unknown = true
		pause()
	}
	t.Fatalf("child submission returned before its declared cut: %+v, %v", settlement, err)
}
