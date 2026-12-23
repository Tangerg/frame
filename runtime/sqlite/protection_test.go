package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Tangerg/frame/internal/testcheck"
	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/sdk/go"
	"github.com/Tangerg/frame/sdk/go/value"
)

func testAttempt(store Store) framehost.Attempt {
	source := frame.UnitRef{InstallationID: "provider", Release: value.Hash(nil), UnitID: "main"}
	units := []framehost.UnitBinding{{Source: source, Configuration: value.Hash(nil)}}
	return framehost.Attempt{ID: "execution", Epoch: store.Epoch(), Source: source, Units: units, Realm: "realm", Profile: frame.LocalProcess, Scope: "scope", ScopeGeneration: 1, Generation: 1}
}

// dependentAttempt runs a unit that imports from another one of its installation.
func dependentAttempt(t *testing.T, store Store) framehost.Attempt {
	t.Helper()
	service, err := frame.NewContract[string]("text", "1")
	testcheck.NoError(t, err)
	attempt := testAttempt(store)
	provider := attempt.Source
	provider.UnitID = "dependency"
	attempt.Units[0].Imports = []framehost.ImportBinding{{Slot: "text", Contract: service.Ref(), Providers: []frame.ExportRef{provider.Export("text", service.Ref())}}}
	attempt.Units = append(attempt.Units, framehost.UnitBinding{Source: provider, Configuration: value.Hash(nil)})
	return attempt
}

func TestAttemptProtectionRequiresOneRealizableInstallationGraph(t *testing.T) {
	store, _, _ := testStore(t)
	attempt := dependentAttempt(t, store)
	inverted := attempt
	inverted.Source = attempt.Units[1].Source
	if state, err := store.RecordAttempt(t.Context(), inverted); state != framehost.NotCommitted || !errors.Is(err, frame.ErrInvalid) {
		t.Fatalf("a dependency claimed its consumer's protection: %s, %v", state, err)
	}
	for _, field := range []string{"release", "configuration"} {
		t.Run(field, func(t *testing.T) {
			candidate := attempt
			candidate.ID = field
			candidate.Units = attempt.Binding().Clone().Units
			dependency := &candidate.Units[1]
			other := value.Hash([]byte("another installation state"))
			if field == "release" {
				dependency.Source.Release = other
				candidate.Units[0].Imports[0].Providers[0].UnitRef = dependency.Source
			} else {
				dependency.Configuration = other
			}
			if state, err := store.RecordAttempt(t.Context(), candidate); state != framehost.NotCommitted || !errors.Is(err, frame.ErrInvalid) {
				t.Fatalf("recorded conflicting %s for one installation: %s, %v", field, state, err)
			}
		})
	}
	if state, err := store.RecordAttempt(t.Context(), attempt); state != framehost.Committed || err != nil {
		t.Fatalf("original root lost its dependencies: %s, %v", state, err)
	}
}

func protectedAttempt(t *testing.T, store Store) framehost.Attempt {
	t.Helper()
	attempt := testAttempt(store)
	if state, err := store.RecordAttempt(t.Context(), attempt); state != framehost.Committed || err != nil {
		t.Fatalf("original attempt approval: %s, %v", state, err)
	}
	return attempt
}

func protectedUse(t *testing.T, store Store, attempt framehost.Attempt) framehost.UseApproval {
	t.Helper()
	approval := framehost.UseApproval{ID: "use", ExecutionID: attempt.ID, Realm: framehost.RealmID(attempt.Realm), Scope: "scope", ScopeGeneration: 1, Epoch: store.Epoch(), Binding: attempt.Binding()}
	testcheck.NoError(t, store.admission.Admit(t.Context(), func(ctx context.Context) error { _, err := store.ApproveUse(ctx, approval); return err }))
	return approval
}

func TestProtectionSettlementValidatesOriginalRequest(t *testing.T) {
	for _, kind := range []string{"attempt", "host use", "realm use"} {
		t.Run(kind, func(t *testing.T) {
			store, _, admission := testStore(t)
			attempt := protectedAttempt(t, store)
			proof := attempt.LocalExit("not-started", "original execution never started")
			var corrupt, protectedQuery string
			var id string
			var settle func() error
			switch kind {
			case "attempt":
				id = attempt.ID
				corrupt = `UPDATE frame_attempts SET request_digest=? WHERE id=?`
				protectedQuery = `SELECT acknowledged=0 AND proof IS NULL FROM frame_attempts WHERE id=?`
				settle = func() error { return store.SettleAttempt(t.Context(), attempt, proof) }
			case "host use":
				approval := protectedUse(t, store, attempt)
				id = approval.ID
				corrupt = `UPDATE frame_use_approvals SET request_digest=? WHERE id=?`
				protectedQuery = `SELECT proof IS NULL FROM frame_use_approvals WHERE id=?`
				settle = func() error { return store.SettleUse(t.Context(), approval, frame.ReleaseProof{CloseID: 1}) }
			case "realm use":
				approval := protectedUse(t, store, attempt)
				id = approval.ID
				corrupt = `UPDATE frame_use_approvals SET request_digest=? WHERE id=?`
				protectedQuery = `SELECT proof IS NULL FROM frame_use_approvals WHERE id=?`
				store.epoch++
				settle = func() error { return store.SettleRealmExit(t.Context(), id, proof) }
			}
			_, err := store.db.ExecContext(t.Context(), corrupt, value.Hash([]byte("corrupted request")), id)
			testcheck.NoError(t, err)
			testcheck.Error(t, settle(), "corrupted original request was allowed to release execution protection")
			if admission.RecoveryError() == nil {
				t.Error("storage integrity failure did not require recovery")
			}
			var protected bool
			testcheck.NoError(t, store.db.QueryRowContext(t.Context(), protectedQuery, id).Scan(&protected))
			if !protected {
				t.Error("refused settlement released the original protection")
			}
		})
	}
}

func TestProtectionApprovalValidatesOriginalRecord(t *testing.T) {
	for _, operation := range []string{"repeat attempt", "repeat use", "child use"} {
		t.Run(operation, func(t *testing.T) {
			store, _, admission := testStore(t)
			attempt := protectedAttempt(t, store)
			var corrupt string
			var id string
			var approve func() error
			switch operation {
			case "repeat attempt":
				id = attempt.ID
				corrupt = `UPDATE frame_attempts SET request_digest=? WHERE id=?`
				approve = func() error { _, err := store.RecordAttempt(t.Context(), attempt); return err }
			case "repeat use", "child use":
				approval := protectedUse(t, store, attempt)
				id = approval.ID
				corrupt = `UPDATE frame_use_approvals SET request_digest=? WHERE id=?`
				if operation == "child use" {
					approval.ParentID, approval.ID = approval.ID, "child-use"
				}
				approve = func() error {
					return admission.Admit(t.Context(), func(ctx context.Context) error { _, err := store.ApproveUse(ctx, approval); return err })
				}
			}
			_, err := store.db.ExecContext(t.Context(), corrupt, value.Hash([]byte("corrupted request")), id)
			testcheck.NoError(t, err)
			testcheck.ErrorIs(t, approve(), errProtectionIntegrity, "corrupted original record lost its integrity evidence")
			testcheck.ErrorIs(t, admission.Admit(t.Context(), func(context.Context) error { t.Error("corrupt Store admitted a write"); return nil }), framehost.ErrRecoveryRequired, "corrupt protection did not fence admission")
		})
	}
}

func TestStoredAttemptProofMustProveItsOriginalExit(t *testing.T) {
	for _, field := range []string{"attempt", "kind", "evidence"} {
		t.Run(field, func(t *testing.T) {
			store, _, _ := testStore(t)
			attempt := protectedAttempt(t, store)
			proof := attempt.LocalExit("not-started", "original execution never started")
			switch field {
			case "attempt":
				proof.AttemptID = "foreign-execution"
			case "kind":
				proof.Kind = ""
			case "evidence":
				proof.Evidence = nil
			}
			encoded, err := json.Marshal(proof)
			testcheck.NoError(t, err)
			_, err = store.db.ExecContext(t.Context(), `UPDATE frame_attempts SET proof=? WHERE id=?`, encoded, attempt.ID)
			testcheck.NoError(t, err)
			if record, err := store.Attempt(t.Context(), attempt.ID); err == nil {
				t.Errorf("malformed exit proof restored: %+v", record)
			}
		})
	}
}

func TestStoredRealmUseProofMustMatchItsOriginalExecution(t *testing.T) {
	for _, field := range []string{"execution", "realm", "evidence"} {
		t.Run(field, func(t *testing.T) {
			store, _, _ := testStore(t)
			attempt := protectedAttempt(t, store)
			approval := protectedUse(t, store, attempt)
			proof := attempt.LocalExit("not-started", "original execution never started")
			switch field {
			case "execution":
				proof.AttemptID = "foreign-execution"
			case "realm":
				proof.Realm = "foreign-realm"
			case "evidence":
				proof.Evidence = nil
			}
			encoded, err := json.Marshal(UseProof{Realm: &proof})
			testcheck.NoError(t, err)
			_, err = store.db.ExecContext(t.Context(), `UPDATE frame_use_approvals SET proof=? WHERE id=?`, encoded, approval.ID)
			testcheck.NoError(t, err)
			if record, err := store.Use(t.Context(), approval.ID); err == nil {
				t.Errorf("foreign or missing execution proof restored: %+v", record)
			}
		})
	}
}

func TestStoredAttemptRequiresCompleteScope(t *testing.T) {
	store, _, _ := testStore(t)
	attempt := protectedAttempt(t, store)
	attempt.ScopeGeneration = 0
	encoded, err := json.Marshal(attempt)
	testcheck.NoError(t, err)
	_, err = store.db.ExecContext(t.Context(), `UPDATE frame_attempts SET request=?,request_digest=? WHERE id=?`, encoded, value.Hash(encoded), attempt.ID)
	testcheck.NoError(t, err)
	_, err = store.Attempt(t.Context(), attempt.ID)
	testcheck.Error(t, err, "stored attempt accepted a scope without its generations")
}

func TestRetirementObservationReadsExactParticipants(t *testing.T) {
	store, _, admission := testStore(t)
	ctx := t.Context()
	original := protectedAttempt(t, store)
	foreign := original
	foreign.ID, foreign.Realm = "foreign", "other-realm"
	state, err := store.RecordAttempt(ctx, foreign)
	testcheck.NoError(t, err)
	testcheck.Equal(t, state, framehost.Committed, "record unrelated attempt")
	service, err := frame.NewContract[string]("dependency", "1")
	testcheck.NoError(t, err)
	pending := original
	pending.ID, pending.Realm = "pending-consumer", "consumer-realm"
	pending.Source.InstallationID = "consumer"
	pending.Source.Release = value.Hash([]byte("consumer"))
	dependency := original.Source.Export("dependency", service.Ref())
	pending.Units = []framehost.UnitBinding{
		original.Units[0],
		{Source: pending.Source, Configuration: value.Hash(nil), Imports: []framehost.ImportBinding{{Slot: "dependency", Contract: service.Ref(), Providers: []frame.ExportRef{dependency}}}},
	}
	state, err = store.RecordAttempt(ctx, pending)
	testcheck.NoError(t, err)
	testcheck.Equal(t, state, framehost.Committed, "record original release's dependent attempt")
	approval := framehost.UseApproval{
		ID: "original-use", ExecutionID: "different-execution", Instances: []string{original.ID}, Realm: framehost.RealmID(original.Realm),
		Scope: original.Scope, ScopeGeneration: original.ScopeGeneration, Epoch: store.Epoch(), Binding: original.Binding(),
	}
	testcheck.NoError(t, admission.Admit(ctx, func(ctx context.Context) error {
		_, err := store.ApproveUse(ctx, approval)
		return err
	}))
	testcheck.NoError(t, store.SettleUse(ctx, approval, frame.ReleaseProof{CloseID: 1}))
	held := approval
	held.ID, held.ExecutionID, held.Realm = "pending-use", "another-execution", framehost.RealmID(pending.Realm)
	held.Instances, held.Binding = nil, pending.Binding()
	testcheck.NoError(t, admission.Admit(ctx, func(ctx context.Context) error {
		_, err := store.ApproveUse(ctx, held)
		return err
	}))
	for _, attempt := range []framehost.Attempt{original, foreign} {
		testcheck.NoError(t, store.SettleAttempt(ctx, attempt, attempt.LocalExit("exited", "original execution ended")))
	}
	scope := ProtectionScope{Release: original.Source.ReleaseRef, Realms: []framehost.RealmID{framehost.RealmID(original.Realm)}}
	observed, err := store.ObserveProtection(ctx, scope)
	testcheck.NoError(t, err)
	if len(observed.Attempts) != 2 || observed.Attempts[0].Attempt.ID != original.ID || !observed.Attempts[0].ExitProven() || observed.Attempts[1].Attempt.ID != pending.ID ||
		len(observed.Uses) != 2 || observed.Uses[0].Approval.ID != approval.ID || !observed.Uses[0].Released() || observed.Uses[1].Approval.ID != held.ID {
		t.Fatalf("wrong retirement protection: %+v", observed)
	}
	_, err = store.db.ExecContext(ctx, `UPDATE frame_attempts SET request_digest=? WHERE id=?`, value.Hash([]byte("corrupted history")), foreign.ID)
	testcheck.NoError(t, err)
	observed, err = store.ObserveProtection(ctx, scope)
	if err != nil || len(observed.Attempts) != 2 {
		t.Fatalf("unrelated history prevented scoped observation: %+v, %v", observed, err)
	}
}

func TestReadsAndReopenRejectUnprovenState(t *testing.T) {
	for _, test := range []struct {
		name         string
		acknowledged int
		use          bool
		proofJSON    string
		withProof    bool
		foreignRealm bool
	}{
		{name: "acknowledgement without proof", acknowledged: 1},
		{name: "unknown acknowledgement", acknowledged: 2, withProof: true},
		{name: "handoff with foreign proof", withProof: true, foreignRealm: true},
		{name: "released attempt with foreign proof", acknowledged: 1, withProof: true, foreignRealm: true},
		{name: "empty use evidence", use: true},
		{name: "null use evidence", use: true, proofJSON: "null"},
		{name: "released use with foreign proof", use: true, withProof: true, foreignRealm: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "store.db")
			store, err := Open(t.Context(), testConfig(path, framehost.NewAdmission()))
			testcheck.NoError(t, err)
			t.Cleanup(func() { _ = store.Close() })
			attempt := protectedAttempt(t, store)
			proof := attempt.LocalExit("not-started", "original execution never started")
			if test.foreignRealm {
				proof.Realm = "foreign-realm"
			}
			var encoded []byte
			if test.use {
				approval := protectedUse(t, store, attempt)
				testcheck.NoError(t, store.SettleAttempt(t.Context(), attempt, attempt.LocalExit("not-started", "original execution never started")))
				encoded = []byte(test.proofJSON)
				if test.withProof {
					encoded, err = json.Marshal(UseProof{Realm: &proof})
					testcheck.NoError(t, err)
				}
				_, err := store.db.ExecContext(t.Context(), `UPDATE frame_use_approvals SET proof=CAST(? AS BLOB) WHERE id=?`, string(encoded), approval.ID)
				testcheck.NoError(t, err)
				_, err = store.Use(t.Context(), approval.ID)
				testcheck.Error(t, err, "individual use lookup accepted invalid evidence")
			} else {
				if test.withProof {
					encoded, err = json.Marshal(proof)
					testcheck.NoError(t, err)
				}
				// Simulate on-disk corruption that bypassed the schema constraint.
				_, err := store.db.ExecContext(t.Context(), `PRAGMA ignore_check_constraints=ON`)
				testcheck.NoError(t, err)
				_, err = store.db.ExecContext(t.Context(), `UPDATE frame_attempts SET acknowledged=?,proof=? WHERE id=?`, test.acknowledged, encoded, attempt.ID)
				testcheck.NoError(t, err)
				_, err = store.Attempt(t.Context(), attempt.ID)
				testcheck.Error(t, err, "individual attempt lookup accepted invalid evidence")
			}
			if observed, err := store.ObserveProtection(t.Context(), ProtectionScope{Instances: []string{attempt.ID}}); err == nil || len(observed.Attempts) != 0 || len(observed.Uses) != 0 {
				t.Fatalf("observation exposed a partial protection snapshot: %+v, %v", observed, err)
			}
			epoch := store.Epoch()
			testcheck.NoError(t, store.Close())
			reopened, err := Open(t.Context(), testConfig(path, framehost.NewAdmission()))
			_ = reopened.Close()
			testcheck.Error(t, err, "reopen accepted invalid protection evidence")
			database, err := sql.Open("sqlite", path)
			testcheck.NoError(t, err)
			defer database.Close()
			var persistedEpoch uint64
			if err := database.QueryRowContext(t.Context(), `SELECT epoch FROM frame_meta`).Scan(&persistedEpoch); err != nil || persistedEpoch != epoch {
				t.Fatalf("rejected recovery advanced epoch: got=%d want=%d err=%v", persistedEpoch, epoch, err)
			}
		})
	}
}

func TestReopenDerivesProtectionRecoveryFromValidatedRecords(t *testing.T) {
	for _, test := range []struct {
		name             string
		state            framehost.AttemptState
		approveUse       bool
		settleUse        bool
		dependencies     int
		pending          int
		recoveryRequired bool
	}{
		{name: "approved attempt", state: framehost.AttemptApproved, dependencies: 1, pending: 1, recoveryRequired: true},
		{name: "pending acknowledgement", state: framehost.AttemptHandoff, pending: 1, recoveryRequired: true},
		{name: "released attempt", state: framehost.AttemptReleased},
		{name: "approved use", state: framehost.AttemptReleased, approveUse: true, dependencies: 1, recoveryRequired: true},
		{name: "released use", state: framehost.AttemptReleased, settleUse: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "store.db")
			store, err := Open(t.Context(), testConfig(path, framehost.NewAdmission()))
			testcheck.NoError(t, err)
			t.Cleanup(func() { _ = store.Close() })
			attempt := protectedAttempt(t, store)
			if test.approveUse || test.settleUse {
				approval := protectedUse(t, store, attempt)
				if test.settleUse {
					testcheck.NoError(t, store.SettleUse(t.Context(), approval, frame.ReleaseProof{CloseID: 1}))
				}
			}
			proof := attempt.LocalExit("not-started", "original execution never started")
			switch test.state {
			case framehost.AttemptHandoff:
				err = store.AcceptExit(t.Context(), proof)
			case framehost.AttemptReleased:
				err = store.SettleAttempt(t.Context(), attempt, proof)
			}
			testcheck.NoError(t, err)
			testcheck.NoError(t, store.Close())
			admission := framehost.NewAdmission()
			reopened, err := Open(t.Context(), testConfig(path, admission))
			testcheck.NoError(t, err)
			defer reopened.Close()
			if got := admission.RecoveryError() != nil; got != test.recoveryRequired {
				t.Fatalf("recovery required=%v want=%v", got, test.recoveryRequired)
			}
			if dependencies, err := reopened.ExecutionDependencies(t.Context()); err != nil || len(dependencies) != test.dependencies {
				t.Fatalf("protection=%+v want count=%d err=%v", dependencies, test.dependencies, err)
			}
			if pending, err := reopened.PendingAttempts(t.Context()); err != nil || len(pending) != test.pending {
				t.Fatalf("pending=%+v want count=%d err=%v", pending, test.pending, err)
			}
		})
	}
}

func TestProtectionRollbackDoesNotFenceHealthyStore(t *testing.T) {
	// The shared transaction runner owns the failure-versus-cancellation
	// classification, so each operation needs only one of the two interruptions.
	for _, test := range []struct {
		operation string
		canceled  bool
	}{
		{"attempt approval", false},
		{"use approval", true},
		{"attempt settlement", true},
		{"use settlement", false},
		{"realm use settlement", true},
	} {
		operation, canceled := test.operation, test.canceled
		t.Run(fmt.Sprintf("%s/canceled=%t", operation, canceled), func(t *testing.T) {
			store, owner, admission := testStore(t)
			attempt := protectedAttempt(t, store)
			approval := protectedUse(t, store, attempt)
			proof := attempt.LocalExit("original-exit", "original execution exited")
			ctx, cancel := context.WithCancelCause(t.Context())
			defer cancel(nil)
			failure := errors.New("test: original write interrupted")
			var apply func(context.Context) error
			var statement string
			switch operation {
			case "attempt approval":
				attempt.ID = "pending-execution"
				statement = "INSERT INTO frame_attempts"
				apply = func(ctx context.Context) error {
					state, err := store.RecordAttempt(ctx, attempt)
					if state != framehost.NotCommitted {
						t.Errorf("rolled-back approval reported %s", state)
					}
					return err
				}
			case "use approval":
				approval.ID = "pending-use"
				statement = "INSERT INTO frame_use_approvals"
				apply = func(ctx context.Context) error {
					return admission.Admit(ctx, func(ctx context.Context) error {
						state, err := store.ApproveUse(ctx, approval)
						if state != framehost.NotCommitted {
							t.Errorf("rolled-back approval reported %s", state)
						}
						return err
					})
				}
			case "attempt settlement":
				statement = "UPDATE frame_attempts"
				apply = func(ctx context.Context) error { return store.SettleAttempt(ctx, attempt, proof) }
			case "use settlement":
				statement = "UPDATE frame_use_approvals"
				apply = func(ctx context.Context) error {
					return store.SettleUse(ctx, approval, frame.ReleaseProof{CloseID: 1})
				}
			case "realm use settlement":
				store.epoch++
				statement = "UPDATE frame_use_approvals"
				apply = func(ctx context.Context) error { return store.SettleRealmExit(ctx, approval.ID, proof) }
			}
			var injected atomic.Bool
			var rollbacks atomic.Int32
			installTransactionFault(t, store, transactionFault{afterExec: func(sql string) error {
				if sql == "ROLLBACK" {
					rollbacks.Add(1)
				}
				if strings.HasPrefix(sql, statement) && injected.CompareAndSwap(false, true) {
					if canceled {
						cancel(failure)
						return nil
					}
					return failure
				}
				return nil
			}})
			err := apply(ctx)
			if !injected.Load() || rollbacks.Load() != 1 || !errors.Is(err, failure) || canceled && !errors.Is(err, context.Canceled) {
				t.Fatalf("original rollback or cause lost: injected=%t rollbacks=%d error=%v", injected.Load(), rollbacks.Load(), err)
			}
			testcheck.ErrorIs(t, admission.RecoveryError(), nil, "confirmed rollback fenced a healthy Store")
			request := []byte("original operation terminal receipt")
			id, err := owner.Prepare(t.Context(), request)
			testcheck.ErrorIs(t, err, nil, "confirmed rollback blocked terminal receipt")
			result, err := owner.Commit(t.Context(), id, request, func(context.Context, Executor) ([]byte, error) { return []byte("finished"), nil })
			if err != nil || result.State != framehost.Committed {
				t.Fatalf("terminal receipt could not settle: %+v %v", result, err)
			}
		})
	}
}

func TestProtectionCommitUncertaintyStillFencesStore(t *testing.T) {
	for _, kind := range []string{"attempt", "use"} {
		t.Run(kind, func(t *testing.T) {
			store, _, admission := testStore(t)
			attempt := protectedAttempt(t, store)
			approval := protectedUse(t, store, attempt)
			failure := errors.New("test: original COMMIT acknowledgement lost")
			var injected atomic.Bool
			installTransactionFault(t, store, transactionFault{afterExec: func(statement string) error {
				if statement == "COMMIT" && injected.CompareAndSwap(false, true) {
					return failure
				}
				return nil
			}})
			var err error
			switch kind {
			case "attempt":
				err = store.SettleAttempt(t.Context(), attempt, attempt.LocalExit("original-exit", "original execution exited"))
			case "use":
				err = store.SettleUse(t.Context(), approval, frame.ReleaseProof{CloseID: 1})
			}
			if !injected.Load() || !errors.Is(err, failure) {
				t.Fatalf("original lost acknowledgement changed: injected=%t error=%v", injected.Load(), err)
			}
			testcheck.ErrorIs(t, admission.Admit(t.Context(), func(context.Context) error { t.Error("unknown COMMIT admitted a write"); return nil }), framehost.ErrRecoveryRequired, "unknown original COMMIT did not fence admission")
		})
	}
}

func TestConfirmedRollbackCannotClearDatabaseCorruption(t *testing.T) {
	path := filepath.Join(t.TempDir(), "corrupt.db")
	testcheck.NoError(t, os.WriteFile(path, []byte(strings.Repeat("not a SQLite database", 8)), 0600))
	db, err := sql.Open("sqlite", path)
	testcheck.NoError(t, err)
	defer db.Close()
	var name string
	failure := db.QueryRowContext(t.Context(), `SELECT name FROM sqlite_schema`).Scan(&name)
	if !databaseCorrupt(failure) {
		t.Fatalf("fixture did not produce real SQLite corruption evidence: %v", failure)
	}
	store, _, admission := testStore(t)
	attempt := testAttempt(store)
	ordinary := store.db.QueryRowContext(t.Context(), `SELECT missing_column FROM frame_attempts`).Scan(&name)
	if ordinary == nil || databaseCorrupt(ordinary) {
		t.Fatalf("fixture did not produce an ordinary SQL failure: %v", ordinary)
	}
	combined := errors.Join(ordinary, failure)
	var injected atomic.Bool
	installTransactionFault(t, store, transactionFault{beforeExec: func(statement string) error {
		if strings.HasPrefix(statement, "INSERT INTO frame_attempts") && injected.CompareAndSwap(false, true) {
			return combined
		}
		return nil
	}})
	state, err := store.RecordAttempt(t.Context(), attempt)
	if state != framehost.NotCommitted || !errors.Is(err, failure) {
		t.Fatalf("rollback changed the original corruption evidence: state=%s error=%v", state, err)
	}
	if !errors.Is(admission.RecoveryError(), framehost.ErrRecoveryRequired) {
		t.Fatal("database corruption left Store admission writable")
	}
}

func TestRefusedProtectionWritesDoNotFenceTheStore(t *testing.T) {
	store, _, a := testStore(t)
	ctx := t.Context()
	ref := frame.UnitRef{InstallationID: "one", Release: value.Hash([]byte("release")), UnitID: "u"}
	binding := framehost.BindingSnapshot{Roots: []frame.ExportRef{}, UnitRoots: []frame.UnitRef{ref}, Units: []framehost.UnitBinding{{Source: ref, Configuration: value.Hash(nil)}}}
	orphan := framehost.UseApproval{ID: "orphan", ParentID: "missing", ExecutionID: "execution", Realm: "realm", Scope: "scope", ScopeGeneration: 1, Epoch: store.Epoch(), Binding: binding}
	err := a.Admit(ctx, func(ctx context.Context) error { _, err := store.ApproveUse(ctx, orphan); return err })
	testcheck.ErrorIs(t, err, sql.ErrNoRows, "use without its parent")
	anonymous := orphan
	anonymous.ParentID, anonymous.ExecutionID = "", ""
	err = a.Admit(ctx, func(ctx context.Context) error { _, err := store.ApproveUse(ctx, anonymous); return err })
	testcheck.ErrorIs(t, err, frame.ErrInvalid, "approval without an execution")
	unknown := testAttempt(store).LocalExit("test", "{}")
	testcheck.ErrorIs(t, store.SettleUse(ctx, orphan, frame.ReleaseProof{CloseID: 1}), nil, "completed Host close with no stored use")
	testcheck.ErrorIs(t, store.SettleRealmExit(ctx, "", unknown), framehost.ErrStaleBinding, "Realm exit of an unknown execution")
	testcheck.ErrorIs(t, store.AcceptExit(ctx, unknown), framehost.ErrStaleBinding, "handoff of an unknown execution")
	testcheck.ErrorIs(t, a.RecoveryError(), nil, "a refused write fenced the store")
}

func TestChildApprovalCannotChangeItsParentsExecution(t *testing.T) {
	store, _, gate := testStore(t)
	parent := protectedUse(t, store, protectedAttempt(t, store))
	child := parent
	child.ID, child.ParentID = "child", parent.ID
	approve := func(request framehost.UseApproval) error {
		return gate.Admit(t.Context(), func(ctx context.Context) error {
			_, err := store.ApproveUse(ctx, request)
			return err
		})
	}
	for _, change := range []func(*framehost.UseApproval){
		func(a *framehost.UseApproval) { a.ExecutionID = "other" },
		func(a *framehost.UseApproval) { a.Realm = "other-realm" },
		func(a *framehost.UseApproval) { a.Scope = "other-scope" },
		func(a *framehost.UseApproval) { a.ScopeGeneration++ },
	} {
		foreign := child
		change(&foreign)
		if err := approve(foreign); !errors.Is(err, ErrConflict) {
			t.Fatalf("accepted a child outside its original delegation: %+v, %v", foreign, err)
		}
	}
	testcheck.ErrorIs(t, approve(child), nil, "original delegation was refused")
}

func TestRecoveredRealmUseRetainsItsFirstReleaseProof(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "store.db")
	store, err := Open(ctx, testConfig(path, framehost.NewAdmission()))
	testcheck.NoError(t, err)
	t.Cleanup(func() { testcheck.Check(t, store.Close()) })
	attempt := protectedAttempt(t, store)
	approval := protectedUse(t, store, attempt)
	proof := attempt.LocalExit("original-exit", "execution exited")
	settle := func(p framehost.ExitProof) error { return store.SettleRealmExit(ctx, approval.ID, p) }
	testcheck.ErrorIs(t, settle(proof), nil, "an exit that the current Host settles was refused")
	otherScope := approval
	otherScope.ScopeGeneration++
	testcheck.ErrorIs(t, store.SettleUse(ctx, otherScope, frame.ReleaseProof{CloseID: 1}), ErrConflict, "local close matched another approval with the same ID")
	testcheck.NoError(t, store.Close())
	store, err = Open(ctx, testConfig(path, framehost.NewAdmission()))
	testcheck.NoError(t, err)
	testcheck.ErrorIs(t, store.SettleUse(ctx, approval, frame.ReleaseProof{CloseID: 1}), framehost.ErrFenced, "new Host accepted a local close for an earlier epoch")
	current := approval
	current.Epoch = store.Epoch()
	testcheck.ErrorIs(t, store.SettleUse(ctx, current, frame.ReleaseProof{CloseID: 1}), ErrConflict, "changing the request epoch released the original approval")
	for _, defect := range []struct {
		name   string
		mutate func(*framehost.ExitProof)
		want   error
	}{
		{"another execution", func(p *framehost.ExitProof) { p.AttemptID = "other" }, framehost.ErrStaleBinding},
		{"another realm", func(p *framehost.ExitProof) { p.Realm = "other" }, framehost.ErrStaleBinding},
		{"missing kind", func(p *framehost.ExitProof) { p.Kind = "" }, frame.ErrInvalid},
		{"missing evidence", func(p *framehost.ExitProof) { p.Evidence = nil }, frame.ErrInvalid},
	} {
		forged := proof
		defect.mutate(&forged)
		testcheck.ErrorIs(t, settle(forged), defect.want, defect.name)
	}
	if record, err := store.Use(ctx, approval.ID); err != nil || record.Released() {
		t.Fatalf("original approval lost protection: %+v, %v", record, err)
	}
	later := attempt.LocalExit("original-exit", "another witness of the same exit")
	for _, stated := range []framehost.ExitProof{proof, later} {
		testcheck.NoError(t, settle(stated))
		record, err := store.Use(ctx, approval.ID)
		if err != nil || !reflect.DeepEqual(record.Proof, &UseProof{Realm: &proof}) {
			t.Fatalf("a later witness replaced the proof that settled this Use: %+v, %v", record.Proof, err)
		}
	}
	testcheck.ErrorIs(t, store.SettleUse(ctx, current, frame.ReleaseProof{CloseID: 1}), ErrConflict, "a Host close settled another epoch's approval")
}

func TestRecoveredRealmExitSettlesExactlyItsScope(t *testing.T) {
	for _, test := range []struct {
		name, useID string
		uses        []string
		execution   bool
	}{
		{"delegated Use", "child", []string{"child", "grandchild"}, false},
		{"root Use", "parent", []string{"child", "grandchild", "parent"}, false},
		{"execution", "", []string{"child", "grandchild", "parent", "unrelated"}, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			store, _, admission := testStore(t)
			ctx := t.Context()
			attempt := protectedAttempt(t, store)
			for _, use := range []struct{ id, parent string }{{"parent", ""}, {"child", "parent"}, {"grandchild", "child"}, {"unrelated", ""}} {
				approval := framehost.UseApproval{
					ID: use.id, ParentID: use.parent, ExecutionID: attempt.ID, Realm: framehost.RealmID(attempt.Realm),
					Scope: attempt.Scope, ScopeGeneration: attempt.ScopeGeneration, Epoch: store.Epoch(), Binding: attempt.Binding(),
				}
				testcheck.NoError(t, admission.Admit(ctx, func(ctx context.Context) error {
					_, err := store.ApproveUse(ctx, approval)
					return err
				}))
			}
			settled := func() (released []string, execution bool) {
				t.Helper()
				uses, err := store.Uses(ctx)
				testcheck.NoError(t, err)
				for _, record := range uses {
					if record.Released() {
						released = append(released, record.Approval.ID)
					}
				}
				record, err := store.Attempt(ctx, attempt.ID)
				testcheck.NoError(t, err)
				return released, record.State() == framehost.AttemptReleased
			}
			proof := attempt.LocalExit("exited", "original scope ended")
			testcheck.NoError(t, store.SettleRealmExit(ctx, test.useID, proof))
			if released, execution := settled(); len(released) != 0 || execution {
				t.Fatalf("the Store settled what its own Host still runs: %v, %t", released, execution)
			}
			store.epoch++
			testcheck.NoError(t, store.SettleRealmExit(ctx, test.useID, proof))
			if released, execution := settled(); !slices.Equal(released, test.uses) || execution != test.execution {
				t.Fatalf("settled %v and execution=%t, want %v and %t", released, execution, test.uses, test.execution)
			}
		})
	}
}
