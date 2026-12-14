package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	"github.com/Tangerg/frame/sdk/go/value"
)

func TestJointSubmissionRequiresTheOriginalLiveAdmission(t *testing.T) {
	store, owner, admission := testStore(t)
	request := []byte("joint-write")
	_, err := owner.PrepareUnder(t.Context(), request)
	testcheck.Error(t, err, "unadmitted caller prepared a submission")
	foreign := framehost.NewAdmission()
	testcheck.Error(t, foreign.Admit(t.Context(), func(ctx context.Context) error {
		_, err := owner.PrepareUnder(ctx, request)
		return err
	}), "foreign authority prepared a submission")
	var escaped context.Context
	var id SubmissionID
	err = admission.Admit(t.Context(), func(ctx context.Context) error {
		escaped = ctx
		var err error
		id, err = owner.PrepareUnder(ctx, request)
		if err != nil {
			return err
		}
		settlement, err := owner.CommitUnder(ctx, id, request, func(ctx context.Context, tx Executor) ([]byte, error) {
			_, err := tx.ExecContext(ctx, `INSERT INTO documents VALUES('joint','converter',?,1)`, value.Hash([]byte("release")))
			return []byte("joint"), err
		})
		if err == nil && settlement.State != framehost.Committed {
			t.Fatalf("joint settlement = %+v", settlement)
		}
		return err
	})
	testcheck.NoError(t, err)
	_, err = owner.PrepareUnder(escaped, []byte("late"))
	testcheck.Error(t, err, "expired admission context created a submission")
	_, err = owner.CommitUnder(escaped, id, request, func(context.Context, Executor) ([]byte, error) {
		t.Fatal("expired admission ran a mutation")
		return nil, nil
	})
	testcheck.Error(t, err, "expired context reentered the original transaction")
	var count int
	if err := store.Read(t.Context(), func(tx Reader) error {
		return tx.QueryRowContext(t.Context(), `SELECT count(*) FROM documents WHERE id='joint'`).Scan(&count)
	}); err != nil || count != 1 {
		t.Fatalf("joint write count = %d, %v", count, err)
	}
}

func TestSubmissionCapacityRetainsUnsettledPrefix(t *testing.T) {
	admission := framehost.NewAdmission()
	config := testConfig(filepath.Join(t.TempDir(), "bounded.db"), admission)
	config.MaxSubmissionsPerOwner = 2
	store, err := Open(t.Context(), config)
	testcheck.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	owner, err := store.Owner("documents")
	testcheck.NoError(t, err)
	first, err := owner.Prepare(t.Context(), []byte("first"))
	testcheck.NoError(t, err)
	second, err := owner.Prepare(t.Context(), []byte("second"))
	testcheck.NoError(t, err)
	if _, err := owner.Prepare(t.Context(), []byte("third")); !errors.Is(err, frame.ErrCapacity) {
		t.Fatalf("unsettled capacity = %v", err)
	}
	testcheck.NoError(t, owner.CompactSettled(t.Context()))
	_, err = owner.Prepare(t.Context(), []byte("third"))
	testcheck.ErrorIs(t, err, frame.ErrCapacity, "compaction guessed an unsettled outcome")
	if _, err := owner.Commit(t.Context(), first, []byte("first"), func(context.Context, Executor) ([]byte, error) {
		return []byte("original evidence"), nil
	}); err != nil {
		t.Fatal(err)
	}
	_, err = owner.Prepare(t.Context(), []byte("third"))
	testcheck.ErrorIs(t, err, frame.ErrCapacity, "the owner retained its receipts until explicit compaction")
	testcheck.NoError(t, owner.CompactSettled(t.Context()))
	third, err := owner.Prepare(t.Context(), []byte("third"))
	if err != nil || third.Sequence != second.Sequence+1 {
		t.Fatalf("reclaimed capacity = %+v, %v", third, err)
	}
	_, err = owner.Settlement(t.Context(), first, []byte("first"))
	testcheck.ErrorIs(t, err, ErrEvidenceExpired, "compacted sequence was reusable")
	if _, err := owner.Commit(t.Context(), first, []byte("first"), func(context.Context, Executor) ([]byte, error) {
		t.Fatal("expired original intent was executed again")
		return nil, nil
	}); !errors.Is(err, ErrEvidenceExpired) {
		t.Fatalf("expired commit = %v", err)
	}
}

func TestOnlyTheMatchedRequestCanObserveOrSettle(t *testing.T) {
	_, owner, admission := testStore(t)
	request := []byte("original")
	id, err := owner.Prepare(t.Context(), request)
	testcheck.NoError(t, err)
	checkedReplay := func() {
		t.Helper()
		err := admission.Admit(t.Context(), func(admitted context.Context) error {
			ctx, cancel := context.WithCancel(admitted)
			cancel()
			settlement, err := owner.CommitUnder(ctx, id, []byte("different"),
				func(context.Context, Executor) ([]byte, error) { t.Fatal("wrong mutation ran"); return nil, nil })
			if settlement.Evidence != nil || !settlement.Digest.IsZero() || settlement.State != "" {
				t.Fatalf("wrong request observed original data: %+v", settlement)
			}
			return err
		})
		testcheck.ErrorIs(t, err, context.Canceled, "canceled unauthenticated request")
	}
	checkedReplay()
	applied := false
	state, err := owner.Commit(t.Context(), id, request, func(context.Context, Executor) ([]byte, error) { applied = true; return []byte("evidence"), nil })
	if err != nil || !applied || state.State != framehost.Committed {
		t.Fatalf("original submission did not execute: %+v %v", state, err)
	}
	checkedReplay()
	state, err = owner.Settlement(t.Context(), id, []byte("different"))
	if !errors.Is(err, ErrConflict) || state.Evidence != nil || !state.Digest.IsZero() {
		t.Fatalf("read conflict exposed original data: %+v %v", state, err)
	}
}

func TestInterruptedCommitObservesTheOriginalBusinessResult(t *testing.T) {
	store, owner, admission := testStore(t)
	req := []byte("original")
	id, err := owner.Prepare(t.Context(), req)
	testcheck.NoError(t, err)
	failure := errors.New("test: commit acknowledgement interrupted")
	var interrupted atomic.Bool
	installTransactionFault(t, store, transactionFault{afterExec: func(statement string) error {
		if statement == "COMMIT" && interrupted.CompareAndSwap(false, true) {
			panic(failure)
		}
		return nil
	}})
	func() {
		defer func() {
			got := recover()
			if cause, ok := got.(error); !ok || !errors.Is(cause, failure) {
				t.Fatalf("lost the original commit interruption: %v", got)
			}
		}()
		_, _ = owner.Commit(t.Context(), id, req, func(ctx context.Context, tx Executor) ([]byte, error) {
			return insertFaultDocument(ctx, tx, "original")
		})
	}()
	committed, err := owner.Settlement(t.Context(), id, req)
	if err != nil || committed.State != framehost.Committed || string(committed.Evidence) != "document:original" {
		t.Fatalf("lost the real commit: %+v, %v", committed, err)
	}
	assertFaultDocumentCount(t, store, 1)
	testcheck.NoError(t, admission.RecoveryError())
	_, err = owner.Prepare(t.Context(), []byte("next"))
	testcheck.NoError(t, err)
}

func TestRejectedInstallationLeavesTheNextInstallationAdmissible(t *testing.T) {
	a := framehost.NewAdmission()
	cfg := testConfig(filepath.Join(t.TempDir(), "state"), a)
	reject := errors.New("index unavailable")
	cfg.Owners[0].ProjectInstallation = func(context.Context, Executor, framehost.InstallationChange) error { return reject }
	store, err := Open(t.Context(), cfg)
	testcheck.NoError(t, err)
	defer store.Close()
	h, err := framehost.New(t.Context(), framehost.Config{Authority: store})
	testcheck.NoError(t, err)
	defer h.Close(context.Background())
	p, err := framehost.Define(framehost.Definition{Revision: value.Hash(nil)})
	testcheck.NoError(t, err)
	install := framehost.InstallationConfig{ID: "example", Plugin: p}
	_, err = h.Install(t.Context(), install)
	testcheck.ErrorIs(t, err, reject, "first rejection")
	reject = nil
	_, err = h.Install(t.Context(), install)
	testcheck.NoError(t, err)
}

func TestInterruptedInstallationProjectionPreservesRollbackThroughHostRecovery(t *testing.T) {
	admission := framehost.NewAdmission()
	config := testConfig(filepath.Join(t.TempDir(), "installations.db"), admission)
	cause := errors.New("installation projection panicked")
	interrupts := true
	config.Owners[0].ProjectInstallation = func(context.Context, Executor, framehost.InstallationChange) error {
		if interrupts {
			panic(cause)
		}
		return nil
	}
	store, err := Open(t.Context(), config)
	testcheck.NoError(t, err)
	defer store.Close()
	host, err := framehost.New(t.Context(), framehost.Config{Authority: store})
	testcheck.NoError(t, err)
	defer host.Close(context.Background())
	plugin, err := framehost.Define(framehost.Definition{Revision: value.Hash(nil)})
	testcheck.NoError(t, err)
	installation := framehost.InstallationConfig{ID: "example", Plugin: plugin}
	for range 3 {
		finished := make(chan any, 1)
		returned := false
		go func() {
			defer func() { finished <- recover() }()
			_, _ = host.Install(t.Context(), installation)
			returned = true
		}()
		recovered := <-finished
		if returned {
			t.Fatal("interrupted installation returned normally")
		}
		if failure, ok := recovered.(error); !ok || !errors.Is(failure, cause) {
			t.Fatalf("projection panic lost its original cause: %v", recovered)
		}
		records, err := store.Installations(t.Context())
		if err != nil || len(records) != 0 {
			t.Fatalf("rolled-back projection retained installation facts: records=%v error=%v", records, err)
		}
		if !errors.Is(admission.RecoveryError(), framehost.ErrRecoveryRequired) {
			t.Fatalf("interrupted Host boundary remained open: %v", admission.RecoveryError())
		}
		// The Host did not observe SQLite's rollback acknowledgement. Restore the
		// original store's facts before allowing another installation attempt.
		testcheck.NoError(t, host.Restore(t.Context(), nil))
		testcheck.NoError(t, admission.Recover(t.Context(), func(context.Context) error { return nil }))
	}
	interrupts = false
	_, err = host.Install(t.Context(), installation)
	testcheck.NoError(t, err)
}

func TestApplicationCapabilitiesExpireWithTheirOwnerCallback(t *testing.T) {
	store, owner, _ := testStore(t)
	var issuedRead Reader
	testcheck.NoError(t, store.Read(t.Context(), func(reader Reader) error {
		issuedRead = reader
		if _, writable := reader.(Executor); writable {
			t.Fatal("read projection exposes write authority")
		}
		var id string
		testcheck.Error(t, reader.QueryRowContext(t.Context(), `INSERT INTO documents VALUES('denied','p','r',1) RETURNING id`).Scan(&id), "query-only projection originated a business write")
		return nil
	}))
	_, err := issuedRead.QueryContext(t.Context(), `SELECT * FROM documents`)
	testcheck.ErrorIs(t, err, sql.ErrTxDone, "read capability survived its callback")
	var issuedWrite Executor
	rolledBack := errors.New("rollback")
	err = owner.Update(t.Context(), func(ctx context.Context, tx Executor) error {
		issuedWrite = tx
		if _, err := tx.ExecContext(ctx, `INSERT INTO documents VALUES('original','p','r',1)`); err != nil {
			return err
		}
		return rolledBack
	})
	if !errors.Is(err, rolledBack) {
		t.Fatal(err)
	}
	_, err = issuedWrite.ExecContext(t.Context(), `DELETE FROM documents`)
	testcheck.ErrorIs(t, err, sql.ErrTxDone, "write capability survived its callback")
	var count int
	if err := store.Read(t.Context(), func(reader Reader) error {
		return reader.QueryRowContext(t.Context(), `SELECT count(*) FROM documents`).Scan(&count)
	}); err != nil || count != 0 {
		t.Fatalf("write escaped its original transaction: count=%d error=%v", count, err)
	}
}

func TestSubmissionSchemaRejectsImpossibleStates(t *testing.T) {
	store, owner, _ := testStore(t)
	for range 3 {
		_, err := owner.Prepare(t.Context(), []byte("original intent"))
		testcheck.NoError(t, err)
	}
	for _, query := range []string{
		`UPDATE frame_submissions SET state='committed_synchronized' WHERE owner_id=? AND sequence=2`,
		`UPDATE frame_submissions SET evidence=x'01' WHERE owner_id=? AND sequence=2`,
		`UPDATE frame_submissions SET state='invalid' WHERE owner_id=? AND sequence=2`,
		`UPDATE frame_submissions SET sequence=1.5 WHERE owner_id=? AND sequence=2`,
		`INSERT INTO frame_submissions(owner_id,sequence,digest,request,state)
			SELECT owner_id,1.5,digest,request,state FROM frame_submissions WHERE owner_id=? AND sequence=2`,
	} {
		if _, err := store.db.ExecContext(t.Context(), query, owner.ID()); err == nil {
			t.Fatalf("schema admitted an impossible submission: %s", query)
		}
	}
	next, err := owner.Prepare(t.Context(), []byte("later intent"))
	testcheck.NoError(t, err)
	testcheck.Equal(t, next.Sequence, uint64(4), "refused write changed issuance")
}

func TestPrepareFencesWrongEndpointsAtTheOriginalCount(t *testing.T) {
	store, owner, admission := testStore(t)
	for range 3 {
		_, err := owner.Prepare(t.Context(), []byte("original intent"))
		testcheck.NoError(t, err)
	}
	err := store.transaction(t.Context(), func(tx Executor) error {
		_, err := tx.ExecContext(t.Context(), `INSERT INTO frame_submissions(owner_id,sequence,digest,request,state)
			SELECT owner_id,4,digest,request,state FROM frame_submissions WHERE owner_id=? AND sequence=2`, owner.ID())
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(t.Context(), `DELETE FROM frame_submissions WHERE owner_id=? AND sequence=2`, owner.ID())
		return err
	})
	testcheck.NoError(t, err)
	next, err := owner.Prepare(t.Context(), []byte("later intent"))
	testcheck.ErrorIs(t, err, ErrIndeterminate, "a retained receipt moved outside its issuance interval")
	testcheck.Equal(t, next, SubmissionID{}, "a damaged interval issued a submission")
	testcheck.ErrorIs(t, admission.RecoveryError(), ErrIndeterminate, "a damaged interval left admission open")
}

func TestCorruptSubmissionFencesEverySettlementBoundary(t *testing.T) {
	const (
		corruptEvidence = `UPDATE frame_submissions SET evidence=x'01'`
		corruptRequest  = `UPDATE frame_submissions SET request=x'01'`
		missingRow      = `DELETE FROM frame_submissions`
	)
	// Each operation reaches the single-row or the ledger scan; together the
	// rows give both scans every corruption the record validation refuses.
	for _, test := range []struct{ operation, corruption string }{
		{"commit", corruptEvidence},
		{"commit", corruptRequest},
		{"settlement", `UPDATE frame_submissions SET state='invalid'`},
		{"settlement", missingRow},
		{"retain", `UPDATE frame_submissions SET digest='invalid'`},
		{"recover", corruptRequest},
		{"compact", missingRow},
		{"compact-settled", `UPDATE frame_submissions SET state='not_committed', evidence=x'01'`},
	} {
		operation, corruption := test.operation, test.corruption
		t.Run(operation+"/"+corruption, func(t *testing.T) {
			store, owner, admission := testStore(t)
			request := []byte("original intent")
			id, err := owner.Prepare(t.Context(), request)
			testcheck.NoError(t, err)
			for _, query := range []string{`PRAGMA ignore_check_constraints=ON`, corruption, `PRAGMA ignore_check_constraints=OFF`} {
				_, err := store.db.ExecContext(t.Context(), query)
				testcheck.NoError(t, err)
			}
			switch operation {
			case "commit":
				_, err = owner.Commit(t.Context(), id, request, func(context.Context, Executor) ([]byte, error) {
					t.Fatal("corrupt intent ran business mutation")
					return nil, nil
				})
			case "settlement":
				_, err = owner.Settlement(t.Context(), id, request)
			case "recover":
				err = owner.RecoverPrepared(t.Context())
			case "retain":
				err = owner.RetainEvidence(t.Context(), id, "business-recovery")
			case "compact":
				err = owner.Compact(t.Context(), id.Sequence)
			case "compact-settled":
				err = owner.CompactSettled(t.Context())
			}
			if !errors.Is(err, ErrIndeterminate) || admission.RecoveryError() == nil {
				t.Fatalf("corrupt submission admitted at %s: error=%v recovery=%v", operation, err, admission.RecoveryError())
			}
		})
	}
}

func TestMissingIssuedEvidenceFencesTheWholeRetainedInterval(t *testing.T) {
	// A maintained count exposes any missing row the same way, so each entry
	// point needs one position. Only a stale count leaves the scanned
	// endpoints and row count to find the first, middle and last gap.
	for _, row := range []struct {
		operation string
		sequence  uint64
	}{
		{"prepare", 2}, {"recover", 1}, {"compact-settled", 3}, {"reopen", 2},
		{"reopen-stale-count", 1}, {"reopen-stale-count", 2}, {"reopen-stale-count", 3},
	} {
		operation, sequence := row.operation, row.sequence
		t.Run(operation+"/"+strconv.FormatUint(sequence, 10), func(t *testing.T) {
			admission := framehost.NewAdmission()
			config := testConfig(filepath.Join(t.TempDir(), "evidence.db"), admission)
			store, err := Open(t.Context(), config)
			testcheck.NoError(t, err)
			defer store.Close()
			owner, err := store.Owner("documents")
			testcheck.NoError(t, err)
			for range 3 {
				_, err := owner.Prepare(t.Context(), []byte("original intent"))
				testcheck.NoError(t, err)
			}
			_, err = store.db.ExecContext(t.Context(), `DELETE FROM frame_submissions WHERE owner_id=? AND sequence=?`, owner.id, sequence)
			testcheck.NoError(t, err)
			switch operation {
			case "prepare":
				_, err = owner.Prepare(t.Context(), []byte("later intent"))
			case "recover":
				err = owner.RecoverPrepared(t.Context())
			case "compact-settled":
				err = owner.CompactSettled(t.Context())
			case "reopen", "reopen-stale-count":
				if operation == "reopen-stale-count" {
					_, err = store.db.ExecContext(t.Context(), `UPDATE frame_owners SET retained_submissions=3 WHERE id=?`, owner.id)
					testcheck.NoError(t, err)
				}
				testcheck.NoError(t, store.Close())
				admission = framehost.NewAdmission()
				config.Admission = admission
				var reopened Store
				reopened, err = Open(t.Context(), config)
				defer reopened.Close()
			}
			if !errors.Is(err, ErrIndeterminate) || admission.RecoveryError() == nil {
				t.Fatalf("lost issued evidence admitted at %s: error=%v recovery=%v", operation, err, admission.RecoveryError())
			}
		})
	}
}

func TestUnissuedAndCompactedIdentitiesDoNotFenceAdmission(t *testing.T) {
	_, owner, admission := testStore(t)
	request := []byte("original intent")
	id, err := owner.Prepare(t.Context(), request)
	testcheck.NoError(t, err)
	unissued := id
	unissued.Sequence++
	_, err = owner.Settlement(t.Context(), unissued, request)
	testcheck.ErrorIs(t, err, ErrUnknownSubmission, "unissued identity")
	testcheck.NoError(t, owner.RecoverPrepared(t.Context()))
	testcheck.NoError(t, owner.CompactSettled(t.Context()))
	_, err = owner.Settlement(t.Context(), id, request)
	testcheck.ErrorIs(t, err, ErrEvidenceExpired, "compacted identity")
	if admission.RecoveryError() != nil {
		t.Fatalf("ordinary identity error fenced the owner: %v", admission.RecoveryError())
	}
	_, err = owner.Prepare(t.Context(), []byte("next intent"))
	testcheck.ErrorIs(t, err, nil, "compacted interval prevented issuing new evidence")
}

func TestRecoveryValidatesSettledRowsAfterTheFirstPreparedIntent(t *testing.T) {
	store, owner, admission := testStore(t)
	ctx := t.Context()
	request := []byte("original request")
	first, err := owner.Prepare(ctx, request)
	testcheck.NoError(t, err)
	second, err := owner.Prepare(ctx, request)
	testcheck.NoError(t, err)
	if _, err := owner.Commit(ctx, second, request, func(context.Context, Executor) ([]byte, error) {
		return []byte("original evidence"), nil
	}); err != nil {
		t.Fatal(err)
	}
	original, err := owner.Settlement(ctx, second, request)
	if err != nil || string(original.Evidence) != "original evidence" {
		t.Fatalf("settled receipt lost its evidence: %+v, %v", original, err)
	}
	_, err = store.db.ExecContext(ctx, `UPDATE frame_submissions SET request=? WHERE owner_id=? AND sequence=?`, []byte("changed"), second.Owner, second.Sequence)
	testcheck.NoError(t, err)
	if err := owner.RecoverPrepared(ctx); !errors.Is(err, ErrIndeterminate) || admission.RecoveryError() == nil {
		t.Fatalf("corrupt settled row admitted recovery: %v", err)
	}
	pending, err := owner.Settlement(ctx, first, request)
	if err != nil || pending.State != framehost.CommitIndeterminate {
		t.Fatalf("failed recovery changed the prepared intent: %+v, %v", pending, err)
	}
}
