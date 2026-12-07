package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strconv"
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
		}, nil)
		if err == nil && (settlement.State != framehost.Committed || !settlement.Synchronized) {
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
	}, nil)
	testcheck.Error(t, err, "expired context reentered the original transaction")
	var count int
	if err := store.Read(t.Context(), func(tx Reader) error {
		return tx.QueryRowContext(t.Context(), `SELECT count(*) FROM documents WHERE id='joint'`).Scan(&count)
	}); err != nil || count != 1 {
		t.Fatalf("joint write count = %d, %v", count, err)
	}
}

func TestSubmissionCapacityRetainsUnsettledPrefixAndReclaimsOnlyConfirmedEvidence(t *testing.T) {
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
	}, nil); err != nil {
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
	}, nil); !errors.Is(err, ErrEvidenceExpired) {
		t.Fatalf("expired commit = %v", err)
	}
}

func TestOnlyTheMatchedRequestCanSettleOrSynchronize(t *testing.T) {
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
				func(context.Context, Executor) ([]byte, error) { t.Fatal("wrong mutation ran"); return nil, nil },
				func(Settlement) error { t.Fatal("wrong request synchronized an original result"); return nil })
			if settlement.Evidence != nil || !settlement.Digest.IsZero() || settlement.State != "" {
				t.Fatalf("wrong request observed original data: %+v", settlement)
			}
			return err
		})
		testcheck.ErrorIs(t, err, context.Canceled, "canceled unauthenticated request")
	}
	checkedReplay()
	applied := false
	state, err := owner.Commit(t.Context(), id, request, func(context.Context, Executor) ([]byte, error) { applied = true; return []byte("evidence"), nil }, nil)
	if err != nil || !applied || state.State != framehost.Committed {
		t.Fatalf("original submission did not execute: %+v %v", state, err)
	}
	checkedReplay()
	state, err = owner.Settlement(t.Context(), id, []byte("different"))
	if !errors.Is(err, ErrConflict) || state.Evidence != nil || !state.Digest.IsZero() {
		t.Fatalf("read conflict exposed original data: %+v %v", state, err)
	}
}

func TestPostcommitPanicFencesAdmissionUntilTheOwnerRestores(t *testing.T) {
	_, owner, a := testStore(t)
	req := []byte("original")
	id, err := owner.Prepare(t.Context(), req)
	testcheck.NoError(t, err)
	failure := errors.New("projection panicked")
	func() {
		defer func() {
			if got := recover(); got != failure {
				t.Fatalf("original callback panic changed: %v", got)
			}
		}()
		_, _ = owner.Commit(t.Context(), id, req, func(context.Context, Executor) ([]byte, error) { return []byte("original"), nil }, func(Settlement) error { panic(failure) })
	}()
	pending, err := owner.Settlement(t.Context(), id, req)
	if err != nil || pending.State != framehost.Committed || pending.Synchronized || string(pending.Evidence) != "original" {
		t.Fatalf("lost the real commit: %+v, %v", pending, err)
	}
	_, err = owner.Prepare(t.Context(), []byte("next"))
	testcheck.ErrorIs(t, err, framehost.ErrRecoveryRequired, "new work crossed the unsynchronized commit")
	testcheck.NoError(t, owner.Confirm(t.Context(), id))
	testcheck.NoError(t, a.Recover(t.Context(), func(context.Context) error { return nil }))
	_, err = owner.Prepare(t.Context(), []byte("next"))
	testcheck.NoError(t, err)
}

func TestRejectedInstallationReclaimsItsPrivateSubmissionCapacity(t *testing.T) {
	a := framehost.NewAdmission()
	cfg := testConfig(filepath.Join(t.TempDir(), "state"), a)
	cfg.MaxSubmissionsPerOwner = 1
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
	testcheck.ErrorIs(t, err, nil, "settled rejection still occupies the private receipt budget")
}

func TestInterruptedInstallationProjectionReleasesReceiptBeforeHostRecovery(t *testing.T) {
	admission := framehost.NewAdmission()
	config := testConfig(filepath.Join(t.TempDir(), "private-receipts.db"), admission)
	config.MaxSubmissionsPerOwner = 1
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
		var receipts int
		if err := store.Read(t.Context(), func(reader Reader) error {
			return reader.QueryRowContext(t.Context(), `SELECT count(*) FROM frame_submissions WHERE owner_id=?`, store.control.id).Scan(&receipts)
		}); err != nil || receipts != 0 {
			t.Fatalf("settled interruption retained its private receipt before recovery: count=%d error=%v", receipts, err)
		}
		if !errors.Is(admission.RecoveryError(), framehost.ErrRecoveryRequired) {
			t.Fatalf("interrupted Host boundary remained open: %v", admission.RecoveryError())
		}
		// The Host did not observe SQLite's rollback acknowledgement. Restore the
		// original store's facts before allowing another installation attempt.
		records, err = store.RecoverInstallations(t.Context())
		if err != nil || len(records) != 0 {
			t.Fatalf("recovery changed the original rollback: records=%v error=%v", records, err)
		}
		testcheck.NoError(t, host.Restore(t.Context(), nil))
		testcheck.NoError(t, admission.Recover(t.Context(), func(context.Context) error { return nil }))
	}
	interrupts = false
	_, err = host.Install(t.Context(), installation)
	testcheck.ErrorIs(t, err, nil, "settled interruption still occupies the private receipt budget")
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
	id, err := owner.Prepare(t.Context(), []byte("original intent"))
	testcheck.NoError(t, err)
	for _, query := range []string{
		`UPDATE frame_submissions SET synchronized=1 WHERE sequence=?`,
		`UPDATE frame_submissions SET evidence=x'01' WHERE sequence=?`,
		`UPDATE frame_submissions SET state='invalid' WHERE sequence=?`,
	} {
		if _, err := store.db.ExecContext(t.Context(), query, id.Sequence); err == nil {
			t.Fatalf("schema admitted an impossible submission: %s", query)
		}
	}
}

func TestSubmissionSequenceMustRemainAnInteger(t *testing.T) {
	store, owner, _ := testStore(t)
	for range 3 {
		_, err := owner.Prepare(t.Context(), []byte("original intent"))
		testcheck.NoError(t, err)
	}
	_, err := store.db.ExecContext(t.Context(), `UPDATE frame_submissions SET sequence=1.5 WHERE owner_id=? AND sequence=2`, owner.ID())
	testcheck.Error(t, err, "fractional sequence replaced an issued receipt")
	_, err = store.db.ExecContext(t.Context(), `INSERT INTO frame_submissions(owner_id,sequence,digest,request,state)
		SELECT owner_id,1.5,digest,request,state FROM frame_submissions WHERE owner_id=? AND sequence=2`, owner.ID())
	testcheck.Error(t, err, "fractional sequence entered the retained interval")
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
	for _, corruption := range []string{
		`UPDATE frame_submissions SET evidence=x'01'`,
		`UPDATE frame_submissions SET state='not_committed', evidence=x'01'`,
		`UPDATE frame_submissions SET state='invalid'`,
		`UPDATE frame_submissions SET request=x'01'`,
		`UPDATE frame_submissions SET digest='invalid'`,
		`DELETE FROM frame_submissions`,
	} {
		for _, operation := range []string{"commit", "settlement", "pending", "recover", "confirm", "retain", "compact", "compact-settled"} {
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
					}, func(Settlement) error { t.Fatal("corrupt intent synchronized"); return nil })
				case "settlement":
					_, err = owner.Settlement(t.Context(), id, request)
				case "pending":
					_, err = owner.Pending(t.Context())
				case "recover":
					err = owner.RecoverPrepared(t.Context())
				case "confirm":
					err = owner.Confirm(t.Context(), id)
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
}

func TestMissingIssuedEvidenceFencesTheWholeRetainedInterval(t *testing.T) {
	for _, sequence := range []uint64{1, 2, 3} {
		for _, operation := range []string{"prepare", "pending", "recover", "compact-settled", "reopen", "reopen-stale-count"} {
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
				case "pending":
					_, err = owner.Pending(t.Context())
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
	testcheck.NoError(t, owner.Confirm(t.Context(), id))
	testcheck.NoError(t, owner.CompactSettled(t.Context()))
	_, err = owner.Settlement(t.Context(), id, request)
	testcheck.ErrorIs(t, err, ErrEvidenceExpired, "compacted identity")
	if admission.RecoveryError() != nil {
		t.Fatalf("ordinary identity error fenced the owner: %v", admission.RecoveryError())
	}
	_, err = owner.Prepare(t.Context(), []byte("next intent"))
	testcheck.ErrorIs(t, err, nil, "compacted interval prevented issuing new evidence")
}

func TestPendingValidatesSynchronizedRowsAfterTheFirstPendingIntent(t *testing.T) {
	store, owner, admission := testStore(t)
	ctx := t.Context()
	request := []byte("original request")
	first, err := owner.Prepare(ctx, request)
	testcheck.NoError(t, err)
	second, err := owner.Prepare(ctx, request)
	testcheck.NoError(t, err)
	if _, err := owner.Commit(ctx, second, request, func(context.Context, Executor) ([]byte, error) {
		return []byte("original evidence"), nil
	}, nil); err != nil {
		t.Fatal(err)
	}
	pending, err := owner.Pending(ctx)
	if err != nil || len(pending) != 1 || pending[0].ID != first {
		t.Fatalf("unexpected pending submissions: %+v, %v", pending, err)
	}
	original, err := owner.Settlement(ctx, second, request)
	if err != nil || string(original.Evidence) != "original evidence" {
		t.Fatalf("synchronized receipt lost its evidence: %+v, %v", original, err)
	}
	_, err = store.db.ExecContext(ctx, `UPDATE frame_submissions SET request=? WHERE owner_id=? AND sequence=?`, []byte("changed"), second.Owner, second.Sequence)
	testcheck.NoError(t, err)
	pending, err = owner.Pending(ctx)
	if !errors.Is(err, ErrIndeterminate) || pending != nil || admission.RecoveryError() == nil {
		t.Fatalf("corrupt synchronized row returned a partial ledger: %+v, %v", pending, err)
	}
}
