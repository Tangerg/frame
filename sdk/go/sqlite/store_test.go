package sqlite

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	"github.com/Tangerg/frame/sdk/go/value"
	modernc "modernc.org/sqlite"
)

func testConfig(path string, admission framehost.Admission) Config {
	return Config{Path: path, Admission: admission, Owners: []OwnerSchema{{ID: "documents", Statements: []string{`CREATE TABLE documents (id TEXT PRIMARY KEY,installation TEXT NOT NULL,release TEXT NOT NULL,active INTEGER NOT NULL)`}, References: func(ctx context.Context, tx Reader, id framehost.InstallationID) ([]value.Digest, error) {
		rows, err := tx.QueryContext(ctx, `SELECT DISTINCT release FROM documents WHERE installation=? AND active=1`, id)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var result []value.Digest
		for rows.Next() {
			var release value.Digest
			if err := rows.Scan(&release); err != nil {
				return nil, err
			}
			result = append(result, release)
		}
		return result, rows.Err()
	}}}}
}

func testStore(t *testing.T) (Store, Owner, framehost.Admission) {
	t.Helper()
	admission := framehost.NewAdmission()
	store, err := Open(context.Background(), testConfig(filepath.Join(t.TempDir(), "store.db"), admission))
	testcheck.NoError(t, err)
	t.Cleanup(func() { testcheck.Check(t, store.Close()) })
	owner, err := store.Owner("documents")
	testcheck.NoError(t, err)
	testcheck.NoError(t, admission.RegisterUseOwner(owner.UseOwner()))
	return store, owner, admission
}

func TestSubmissionAtomicBindingAndStableConclusion(t *testing.T) {
	store, owner, admission := testStore(t)
	ctx := context.Background()
	request := []byte(`{"operation":"convert-a"}`)
	id, err := owner.Prepare(ctx, request)
	testcheck.NoError(t, err)
	mutations := 0
	settlement, err := owner.Commit(ctx, id, request, func(ctx context.Context, tx Executor) ([]byte, error) {
		mutations++
		_, err := tx.ExecContext(ctx, `INSERT INTO documents VALUES('a','converter',?,1)`, value.Hash([]byte("release")))
		return []byte("document:a"), err
	}, nil)
	if err != nil || settlement.State != framehost.Committed || !settlement.Synchronized {
		t.Fatalf("commit: %+v %v", settlement, err)
	}
	testcheck.ErrorIs(t, admission.Admit(ctx, func(context.Context) error { return admission.CheckUnused(ctx, "converter") }), framehost.ErrInUse, "binding was not visible")
	replayed, err := owner.Commit(ctx, id, request, func(context.Context, Executor) ([]byte, error) { mutations++; return nil, nil }, nil)
	if err != nil || replayed.State != framehost.Committed || mutations != 1 {
		t.Fatalf("repeated mutation: %+v %v count=%d", replayed, err, mutations)
	}
	_, err = owner.Commit(ctx, id, []byte("changed"), func(context.Context, Executor) ([]byte, error) { t.Fatal("conflict executed"); return nil, nil }, nil)
	testcheck.ErrorIs(t, err, ErrConflict, "conflict")
	// The business owner can release its reference without erasing its earlier
	// admission evidence. The conclusion remains framehost.Committed after completion.
	finish, err := owner.Prepare(ctx, []byte("finish"))
	testcheck.NoError(t, err)
	_, err = owner.Commit(ctx, finish, []byte("finish"), func(ctx context.Context, tx Executor) ([]byte, error) {
		_, err := tx.ExecContext(ctx, `UPDATE documents SET active=0 WHERE id='a'`)
		return nil, err
	}, nil)
	testcheck.NoError(t, err)
	testcheck.NoError(t, admission.CheckUnused(ctx, "converter"))
	settlement, err = owner.Settlement(ctx, id, request)
	if err != nil || settlement.State != framehost.Committed {
		t.Fatalf("history followed current references: %+v %v", settlement, err)
	}
	var count int
	if err := store.Read(ctx, func(tx Reader) error { return tx.QueryRowContext(ctx, `SELECT count(*) FROM documents`).Scan(&count) }); err != nil || count != 1 {
		t.Fatalf("business count: %d %v", count, err)
	}
}

func TestCanceledMutationSettlesBeforeAdmissionReopens(t *testing.T) {
	store, owner, admission := testStore(t)
	request := []byte("cancel-before-commit")
	id, err := owner.Prepare(context.Background(), request)
	testcheck.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	settlement, err := owner.Commit(ctx, id, request, func(ctx context.Context, tx Executor) ([]byte, error) {
		_, err := tx.ExecContext(ctx, `INSERT INTO documents VALUES('cancelled','converter',?,1)`, value.Hash(nil))
		cancel()
		return nil, err
	}, nil)
	if !errors.Is(err, context.Canceled) || settlement.State != framehost.NotCommitted {
		t.Fatalf("canceled settlement: %+v %v", settlement, err)
	}
	var count int
	if err := store.Read(context.Background(), func(tx Reader) error {
		return tx.QueryRowContext(context.Background(), `SELECT count(*) FROM documents`).Scan(&count)
	}); err != nil || count != 0 {
		t.Fatalf("mutation survived rollback: %d %v", count, err)
	}
	testcheck.NoError(t, admission.CheckUnused(context.Background(), "converter"))
	_, err = owner.Commit(context.Background(), id, request, func(context.Context, Executor) ([]byte, error) {
		t.Fatal("terminal framehost.NotCommitted was replayed")
		return nil, nil
	}, nil)
	testcheck.NoError(t, err)
}

func TestCompactionPinsContinuousPrefixAndRejectsOldReplay(t *testing.T) {
	store, owner, _ := testStore(t)
	ctx := context.Background()
	first, err := owner.Prepare(ctx, []byte("first"))
	testcheck.NoError(t, err)
	second, err := owner.Prepare(ctx, []byte("second"))
	testcheck.NoError(t, err)
	_, err = owner.Commit(ctx, second, []byte("second"), func(context.Context, Executor) ([]byte, error) { return []byte("second-record"), nil }, nil)
	testcheck.NoError(t, err)
	testcheck.ErrorIs(t, owner.Compact(ctx, second.Sequence), ErrUnsettled, "compacted across prepared intent")
	_, err = owner.Commit(ctx, first, []byte("first"), func(context.Context, Executor) ([]byte, error) { return []byte("first-record"), nil }, nil)
	testcheck.NoError(t, err)
	testcheck.NoError(t, owner.RetainEvidence(ctx, first, "recovery-a"))
	testcheck.ErrorIs(t, owner.Compact(ctx, second.Sequence), ErrUnsettled, "compacted retained evidence")
	testcheck.NoError(t, owner.ReleaseEvidence(ctx, first, "recovery-a"))
	testcheck.NoError(t, owner.RetainEvidence(ctx, second, "recovery-b"))
	var reads, writes int
	installTransactionFault(t, store, transactionFault{beforeExec: func(statement string) error {
		switch statement {
		case "BEGIN":
			reads++
		case "BEGIN IMMEDIATE":
			writes++
		}
		return nil
	}})
	testcheck.NoError(t, owner.CompactSettled(ctx))
	if reads != 0 || writes != 1 {
		t.Fatalf("automatic compaction opened %d read and %d write transactions", reads, writes)
	}
	_, err = owner.Settlement(ctx, first, []byte("first"))
	testcheck.ErrorIs(t, err, ErrEvidenceExpired, "automatic compaction retained the eligible prefix")
	if _, err := owner.Settlement(ctx, second, []byte("second")); err != nil {
		t.Fatalf("automatic compaction discarded retained evidence: %v", err)
	}
	testcheck.NoError(t, owner.ReleaseEvidence(ctx, second, "recovery-b"))
	testcheck.NoError(t, owner.Compact(ctx, second.Sequence))
	_, err = owner.Commit(ctx, second, []byte("second"), func(context.Context, Executor) ([]byte, error) {
		t.Fatal("expired operation executed")
		return nil, nil
	}, nil)
	testcheck.ErrorIs(t, err, ErrEvidenceExpired, "expired replay")
	third, err := owner.Prepare(ctx, []byte("third"))
	testcheck.NoError(t, err)
	if third.Sequence <= second.Sequence {
		t.Fatal("compacted identity was reused")
	}
}

func TestSynchronizedFailureKeepsRecoveryBarrier(t *testing.T) {
	_, owner, admission := testStore(t)
	ctx := context.Background()
	id, err := owner.Prepare(ctx, []byte("sync"))
	testcheck.NoError(t, err)
	failed := errors.New("local authority unavailable")
	settlement, err := owner.Commit(ctx, id, []byte("sync"), func(context.Context, Executor) ([]byte, error) { return []byte("accepted"), nil }, func(Settlement) error { return failed })
	if !errors.Is(err, failed) || settlement.State != framehost.Committed {
		t.Fatalf("known commit lost: %+v %v", settlement, err)
	}
	_, err = owner.Prepare(ctx, []byte("new"))
	testcheck.ErrorIs(t, err, framehost.ErrRecoveryRequired, "barrier opened")
	testcheck.NoError(t, owner.Confirm(ctx, id))
	if admission.RecoveryError() == nil {
		t.Fatal("confirmation cleared unrelated recovery")
	}
	testcheck.NoError(t, admission.Recover(ctx, func(context.Context) error { return nil }))
}

func TestSingleAuthorityAndOwnerSchema(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.db")
	first, err := Open(ctx, testConfig(path, framehost.NewAdmission()))
	testcheck.NoError(t, err)
	if second, err := Open(ctx, testConfig(path, framehost.NewAdmission())); err == nil {
		_ = second.Close()
		t.Fatal("second authority opened")
	}
	id, epoch := first.ID(), first.Epoch()
	testcheck.NoError(t, first.Close())
	second, err := Open(ctx, testConfig(path, framehost.NewAdmission()))
	testcheck.NoError(t, err)
	if second.ID() != id || second.Epoch() <= epoch {
		t.Fatal("authority identity was not preserved")
	}
	testcheck.NoError(t, second.Close())
	config := testConfig(path, framehost.NewAdmission())
	config.Owners[0].Statements = []string{`CREATE TABLE altered (id TEXT PRIMARY KEY)`}
	if altered, err := Open(ctx, config); err == nil {
		_ = altered.Close()
		t.Fatal("changed owner schema opened")
	}
}

func TestCurrentReferencesDoNotUseOldWALSnapshot(t *testing.T) {
	store, owner, admission := testStore(t)
	ctx := context.Background()
	var file string
	testcheck.NoError(t, store.Read(ctx, func(tx Reader) error {
		var sequence int
		var name string
		return tx.QueryRowContext(ctx, `PRAGMA database_list`).Scan(&sequence, &name, &file)
	}))
	reader, err := sql.Open("sqlite", file)
	testcheck.NoError(t, err)
	defer reader.Close()
	old, err := reader.Begin()
	testcheck.NoError(t, err)
	defer old.Rollback()
	var count int
	testcheck.NoError(t, old.QueryRow(`SELECT count(*) FROM documents`).Scan(&count))
	id, err := owner.Prepare(ctx, []byte("wal"))
	testcheck.NoError(t, err)
	_, err = owner.Commit(ctx, id, []byte("wal"), func(ctx context.Context, tx Executor) ([]byte, error) {
		_, err := tx.ExecContext(ctx, `INSERT INTO documents VALUES('wal','converter',?,1)`, value.Hash(nil))
		return nil, err
	}, nil)
	testcheck.NoError(t, err)
	if err := old.QueryRow(`SELECT count(*) FROM documents`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("fixture did not retain old WAL view: %d %v", count, err)
	}
	testcheck.ErrorIs(t, admission.Admit(ctx, func(context.Context) error { return admission.CheckUnused(ctx, "converter") }), framehost.ErrInUse, "current admission missed a committed reference")
}

func TestCrashSettlementUsesOriginalIntent(t *testing.T) {
	for _, phase := range []string{"before-commit", "after-commit"} {
		t.Run(phase, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "crash.db")
			command := exec.Command(os.Args[0], "-test.run=^TestSQLiteCrashChild$")
			command.Env = append(os.Environ(), "FRAME_SQLITE_CHILD="+phase, "FRAME_SQLITE_PATH="+path)
			stdout, err := command.StdoutPipe()
			testcheck.NoError(t, err)
			var stderr bytes.Buffer
			command.Stderr = &stderr
			testcheck.NoError(t, command.Start())
			var id SubmissionID
			if err := json.NewDecoder(bufio.NewReader(stdout)).Decode(&id); err != nil {
				_ = command.Process.Kill()
				_ = command.Wait()
				t.Fatalf("child identity: %v %s", err, stderr.String())
			}
			if err := command.Wait(); err == nil {
				t.Fatal("helper did not crash")
			}
			admission := framehost.NewAdmission()
			store, err := Open(context.Background(), testConfig(path, admission))
			testcheck.NoError(t, err)
			defer store.Close()
			owner, _ := store.Owner("documents")
			if phase == "before-commit" {
				if admission.RecoveryError() == nil {
					t.Fatal("unsettled intent did not fence admission")
				}
				testcheck.NoError(t, owner.RecoverPrepared(context.Background()))
			}
			settlement, err := owner.Settlement(context.Background(), id, []byte("crash"))
			testcheck.NoError(t, err)
			want := framehost.NotCommitted
			if phase == "after-commit" {
				want = framehost.Committed
			}
			if settlement.State != want {
				t.Fatalf("settlement %s, want %s", settlement.State, want)
			}
			var count int
			testcheck.NoError(t, store.Read(context.Background(), func(tx Reader) error {
				return tx.QueryRowContext(context.Background(), `SELECT count(*) FROM documents`).Scan(&count)
			}))
			if (count == 1) != (want == framehost.Committed) {
				t.Fatalf("mutation and evidence diverged: %d %s", count, settlement.State)
			}
		})
	}
}

func TestSQLiteCrashChild(t *testing.T) {
	phase := os.Getenv("FRAME_SQLITE_CHILD")
	if phase == "" {
		return
	}
	store, err := Open(context.Background(), testConfig(os.Getenv("FRAME_SQLITE_PATH"), framehost.NewAdmission()))
	if err != nil {
		panic(err)
	}
	owner, _ := store.Owner("documents")
	id, err := owner.Prepare(context.Background(), []byte("crash"))
	if err != nil {
		panic(err)
	}
	if err := json.NewEncoder(os.Stdout).Encode(id); err != nil {
		panic(err)
	}
	_, err = owner.Commit(context.Background(), id, []byte("crash"), func(ctx context.Context, tx Executor) ([]byte, error) {
		_, err := tx.ExecContext(context.Background(), `INSERT INTO documents VALUES('crash','converter',?,1)`, value.Hash(nil))
		if err != nil {
			return nil, err
		}
		if phase == "before-commit" {
			os.Exit(23)
		}
		return []byte("document:crash"), nil
	}, nil)
	if err != nil {
		panic(err)
	}
	os.Exit(24)
}

func TestExecutionProtectionOutlivesBusinessAndEpoch(t *testing.T) {
	store, _, admission := testStore(t)
	source := framehost.UnitRef{InstallationID: "converter", Release: value.Hash([]byte("release")), UnitID: "backend"}
	attempt := framehost.Attempt{ID: "attempt-1", Epoch: store.Epoch(), Source: source, Units: []framehost.UnitBinding{{Source: source, Configuration: value.Hash(nil)}}, Realm: "runner-1", Profile: framehost.LocalProcess, Scope: "scope", ScopeGeneration: 1, Generation: 1}
	_, err := store.RecordAttempt(context.Background(), attempt)
	testcheck.NoError(t, err)
	if err := admission.CheckUnused(context.Background(), "converter"); err != nil {
		t.Fatalf("idle execution became a business reference: %v", err)
	}
	dependencies, err := store.ExecutionDependencies(context.Background())
	if err != nil || len(dependencies) != 1 {
		t.Fatalf("execution protection: %v %v", dependencies, err)
	}
	attempt.Units[0].Configuration = value.Hash([]byte("changed"))
	_, err = store.RecordAttempt(context.Background(), attempt)
	testcheck.ErrorIs(t, err, ErrConflict, "widened execution")
	admission.RequireRecovery(errors.New("host restarted"))
	proof := framehost.ExitProof{AttemptID: "attempt-1", Realm: "runner-1", ExitID: "wait-1", Kind: "direct-child-wait", Evidence: []byte("original runner wait completed")}
	testcheck.NoError(t, store.ReleaseAttempt(context.Background(), proof))
	testcheck.NoError(t, store.ReleaseAttempt(context.Background(), proof))
	dependencies, err = store.ExecutionDependencies(context.Background())
	if err != nil || len(dependencies) != 0 {
		t.Fatalf("proven exit retained protection: %v %v", dependencies, err)
	}
	if admission.RecoveryError() == nil {
		t.Fatal("exit proof cleared unrelated recovery")
	}
	proof.ExitID = "different"
	testcheck.ErrorIs(t, store.ReleaseAttempt(context.Background(), proof), ErrConflict, "exit identity replaced")
}

func TestInitialStoreRefusesAnyForeignSchemaObject(t *testing.T) {
	for _, ddl := range []string{`CREATE VIEW outside AS SELECT 1`, `CREATE TABLE sqliteX(id)`, `CREATE TABLE sqliteY(id); CREATE TRIGGER sqliteZ AFTER INSERT ON sqliteY BEGIN SELECT 1; END`} {
		path := filepath.Join(t.TempDir(), "store.sqlite")
		db, err := sql.Open("sqlite", path)
		testcheck.NoError(t, err)
		_, err = db.Exec(ddl)
		testcheck.NoError(t, err)
		for range 2 {
			store, err := Open(t.Context(), testConfig(path, framehost.NewAdmission()))
			if err == nil {
				store.Close()
				t.Fatal("foreign schema accepted", ddl)
			}
			var initialized int
			if err := db.QueryRow("SELECT COUNT(*) FROM sqlite_schema WHERE name='frame_meta'").Scan(&initialized); err != nil || initialized != 0 {
				t.Fatalf("unexpected initialization: %d %v", initialized, err)
			}
		}
		testcheck.NoError(t, db.Close())
	}
}

func TestProtectionQueriesExcludeProvenHistory(t *testing.T) {
	store, _, a := testStore(t)
	ctx := t.Context()
	ref := framehost.UnitRef{InstallationID: "one", Release: value.Hash([]byte("release")), UnitID: "u"}
	binding := framehost.BindingSnapshot{Roots: []framehost.ExportRef{}, UnitRoots: []framehost.UnitRef{ref}, Units: []framehost.UnitBinding{{Source: ref, Configuration: value.Hash(nil)}}}
	active := framehost.Attempt{ID: "active", Epoch: store.Epoch(), Source: ref, Units: binding.Units, Realm: "runner", Profile: framehost.LocalProcess, Scope: "scope", ScopeGeneration: 1, Generation: 1}
	_, err := store.RecordAttempt(ctx, active)
	testcheck.NoError(t, err)
	approval := framehost.UseApproval{ID: "use", ExecutionID: active.ID, Realm: "realm", Scope: "scope", ScopeGeneration: 1, Epoch: store.Epoch(), Binding: binding}
	testcheck.NoError(t, a.Admit(ctx, func(ctx context.Context) error { _, err := store.ApproveUse(ctx, approval); return err }))
	historical := active
	historical.ID = "closed-execution"
	_, err = store.RecordAttempt(ctx, historical)
	testcheck.NoError(t, err)
	historicalApproval := approval
	historicalApproval.ID = "closed-use"
	historicalApproval.ExecutionID = historical.ID
	testcheck.NoError(t, a.Admit(ctx, func(ctx context.Context) error { _, err := store.ApproveUse(ctx, historicalApproval); return err }))
	testcheck.NoError(t, store.ReleaseAttempt(ctx, historical.LocalExit("not-started", "original execution never started")))
	testcheck.NoError(t, store.SettleUse(ctx, historicalApproval, frame.ReleaseProof{CloseID: 1}))
	deps, err := store.ExecutionDependencies(ctx)
	if err != nil || len(deps) != 1 || deps[0] != ref.ReleaseRef {
		t.Fatalf("active protection=%+v %v", deps, err)
	}
	_, err = store.Attempt(ctx, active.ID)
	testcheck.NoError(t, err)
	if uses, err := store.ExecutionUses(ctx, active.ID); err != nil || len(uses) != 1 || uses[0].Approval.ID != approval.ID {
		t.Fatalf("execution-specific query read unrelated history: %+v %v", uses, err)
	}
	_, err = store.Use(ctx, approval.ID)
	testcheck.NoError(t, err)
	_, err = store.Attempt(ctx, "unissued")
	testcheck.ErrorIs(t, err, sql.ErrNoRows, "missing original")
	proof := framehost.ExitProof{AttemptID: active.ID, Realm: active.Realm, ExitID: "exit", Kind: "exit", Evidence: []byte("original")}
	testcheck.NoError(t, store.AcceptExit(ctx, proof))
	pending, err := store.PendingAttempts(ctx)
	if err != nil || len(pending) != 1 || pending[0].State() != framehost.AttemptHandoff {
		t.Fatalf("pending handoff=%+v %v", pending, err)
	}
	testcheck.NoError(t, store.ReleaseAttempt(ctx, proof))
	pending, err = store.PendingAttempts(ctx)
	if err != nil || len(pending) != 0 {
		t.Fatalf("acknowledged exit still pending: %+v %v", pending, err)
	}
}

type standaloneQuery struct {
	database  Database
	ctx       context.Context
	statement string
	args      []any
}

func databaseQuery(database Database, ctx context.Context, statement string, args ...any) standaloneQuery {
	return standaloneQuery{database, ctx, statement, args}
}
func (q standaloneQuery) Scan(dest ...any) error {
	return q.database.Read(q.ctx, func(reader Reader) error { return reader.QueryRowContext(q.ctx, q.statement, q.args...).Scan(dest...) })
}

func TestCallbackConclusionKeepsEveryFailure(t *testing.T) {
	callback, cleanup := errors.New("callback"), errors.New("cleanup")
	if err := concludeCallback(nil, callback, cleanup); !errors.Is(err, callback) || !errors.Is(err, cleanup) {
		t.Fatalf("returned failures were not joined: %v", err)
	}
	conclude := func(recovered any, cleanup error) (panicked any) {
		defer func() { panicked = recover() }()
		_ = concludeCallback(recovered, nil, cleanup)
		return nil
	}
	original := struct{ value string }{"original"}
	if panicked := conclude(original, nil); panicked != original {
		t.Fatalf("callback panic was replaced: %v", panicked)
	}
	panicked, _ := conclude(callback, cleanup).(error)
	if !errors.Is(panicked, callback) || !errors.Is(panicked, cleanup) {
		t.Fatalf("cleanup failure was hidden by the callback panic: %v", panicked)
	}
}

func TestReadScopeKeepsSQLitePragmaCaseInsensitivity(t *testing.T) {
	store, _, _ := testStore(t)
	for _, statement := range []string{
		`PRAGMA table_info(frame_meta)`,
		`PRAGMA TABLE_INFO(frame_meta)`,
		`PRAGMA TaBlE_InFo(frame_meta)`,
	} {
		if err := store.Read(t.Context(), func(reader Reader) error {
			rows, err := reader.QueryContext(t.Context(), statement)
			if err != nil {
				return err
			}
			return rows.Close()
		}); err != nil {
			t.Errorf("inspection %q changed with keyword spelling: %v", statement, err)
		}
	}
	for _, statement := range []string{
		`PRAGMA READ_UNCOMMITTED=1`,
		`PRAGMA WaL_CheCkPoInT(TRUNCATE)`,
		`PRAGMA foreign_Key_list(frame_meta)`,
	} {
		if err := store.Read(t.Context(), func(reader Reader) error {
			rows, err := reader.QueryContext(t.Context(), statement)
			if err != nil {
				return err
			}
			return rows.Close()
		}); err == nil {
			t.Errorf("case folding admitted connection mutation %q", statement)
		}
	}
}

func TestLocalExitPreservesMaximumLengthAttemptIdentity(t *testing.T) {
	store, _, _ := testStore(t)
	ref := framehost.UnitRef{InstallationID: "provider", Release: value.Hash(nil), UnitID: "main"}
	units := []framehost.UnitBinding{{Source: ref, Configuration: value.Hash(nil)}}
	attempt := framehost.Attempt{ID: strings.Repeat("<", frame.MaxNameBytes), Epoch: store.Epoch(), Source: ref, Units: units, Realm: "runner", Profile: framehost.LocalProcess, Scope: "scope", ScopeGeneration: 1, Generation: 1}
	proof := attempt.LocalExit("not-started", `{"started":false}`)
	_, err := store.RecordAttempt(t.Context(), attempt)
	testcheck.NoError(t, err)
	if err := store.ReleaseAttempt(context.Background(), proof); err != nil {
		t.Fatalf("approved attempt could not settle its local exit: %v", err)
	}
	record, err := store.Attempt(t.Context(), attempt.ID)
	if err != nil || record.State() != framehost.AttemptReleased || record.Proof == nil || record.Proof.ExitID != attempt.ID {
		t.Fatalf("local exit replaced its original attempt identity: %+v %v", record, err)
	}
}

func TestExitEvidenceIsBoundedByTheProofNotTheRequestBudget(t *testing.T) {
	store, _, _ := testStore(t)
	ref := framehost.UnitRef{InstallationID: "provider", Release: value.Hash(nil), UnitID: "main"}
	units := []framehost.UnitBinding{{Source: ref, Configuration: value.Hash(nil)}}
	attempt := framehost.Attempt{ID: "bounded", Epoch: store.Epoch(), Source: ref, Units: units, Realm: "runner", Profile: framehost.LocalProcess, Scope: "scope", ScopeGeneration: 1, Generation: 1}
	_, err := store.RecordAttempt(t.Context(), attempt)
	testcheck.NoError(t, err)
	oversized := attempt.LocalExit("not-started", strings.Repeat("x", framehost.MaxExitEvidenceBytes+1))
	if err := store.ReleaseAttempt(t.Context(), oversized); err == nil {
		t.Fatal("evidence beyond its bound was recorded")
	}
	testcheck.ErrorIs(t, store.RecordExitProof(t.Context(), attempt.ID, "child", "proof", []byte(strings.Repeat("x", framehost.MaxExitEvidenceBytes+1))), frame.ErrInvalid, "subordinate evidence beyond its bound")
	maximal := attempt.LocalExit("not-started", strings.Repeat("x", framehost.MaxExitEvidenceBytes))
	if err := store.ReleaseAttempt(t.Context(), maximal); err != nil {
		t.Fatalf("evidence within its bound could not settle: %v", err)
	}
}

type acquisitionBoundary string

const (
	beginAcquisition  acquisitionBoundary = "begin"
	policyAcquisition acquisitionBoundary = "read-policy"
)

func (b acquisitionBoundary) loseAcknowledgement(injected *atomic.Bool) transactionFault {
	if b == beginAcquisition {
		return transactionFault{afterExec: func(query string) error {
			if query == "BEGIN IMMEDIATE" && injected.CompareAndSwap(false, true) {
				return context.Canceled
			}
			return nil
		}}
	}
	return transactionFault{afterAuthorize: func(authorizer modernc.AuthorizerFn) error {
		if authorizer != nil && authorizer(modernc.AuthInsert, "", "", "", "") == modernc.AuthorizerDeny && injected.CompareAndSwap(false, true) {
			return context.Canceled
		}
		return nil
	}}
}

func TestAcquisitionAcknowledgementLossSettlesOriginalConnection(t *testing.T) {
	for _, boundary := range []acquisitionBoundary{beginAcquisition, policyAcquisition} {
		t.Run(string(boundary), func(t *testing.T) {
			store, owner, admission := testStore(t)
			var injected atomic.Bool
			installTransactionFault(t, store, boundary.loseAcknowledgement(&injected))
			var err error
			if boundary == beginAcquisition {
				_, err = owner.Prepare(t.Context(), []byte("interrupted acquisition"))
			} else {
				err = store.Read(t.Context(), func(Reader) error {
					t.Fatal("unacknowledged read scope entered its callback")
					return nil
				})
			}
			if !injected.Load() || !errors.Is(err, context.Canceled) {
				t.Fatalf("acquisition boundary not reached: injected=%t error=%v", injected.Load(), err)
			}
			id, err := owner.Prepare(t.Context(), []byte("next acquisition"))
			if err != nil || id.Sequence != 1 || admission.RecoveryError() != nil {
				t.Fatalf("connection returned before its state was restored: id=%+v error=%v recovery=%v", id, err, admission.RecoveryError())
			}
		})
	}
}
