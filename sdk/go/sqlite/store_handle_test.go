package sqlite_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go"
	"github.com/Tangerg/frame/sdk/go/browser"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	"github.com/Tangerg/frame/sdk/go/sqlite"
	"github.com/Tangerg/frame/sdk/go/value"
)

func TestStoreHandlesKeepIssuedCapabilitiesWithTheirOriginalAuthority(t *testing.T) {
	for _, replacement := range []string{"zero", "another authority"} {
		t.Run(replacement, func(t *testing.T) {
			admission := framehost.NewAdmission()
			config := sqlite.Config{
				Path:      filepath.Join(t.TempDir(), "authority.db"),
				Admission: admission,
				Owners: []sqlite.OwnerSchema{{
					ID:         "business",
					Statements: []string{`CREATE TABLE facts (value TEXT NOT NULL)`},
					References: func(context.Context, sqlite.Reader, framehost.InstallationID) ([]value.Digest, error) {
						return nil, nil
					},
				}},
			}
			store, err := sqlite.Open(t.Context(), config)
			testcheck.NoError(t, err)
			copied := store
			t.Cleanup(func() { testcheck.Check(t, copied.Close()) })
			owner, err := store.Owner("business")
			testcheck.NoError(t, err)
			reservation, err := store.ReserveRealmReceipt(t.Context(), "original-operation", value.Hash([]byte("request")), 128)
			testcheck.NoError(t, err)
			id, epoch := store.ID(), store.Epoch()
			if replacement == "zero" {
				store = sqlite.Store{}
			} else {
				config.Path = filepath.Join(t.TempDir(), "other.db")
				config.Admission = framehost.NewAdmission()
				other, err := sqlite.Open(t.Context(), config)
				testcheck.NoError(t, err)
				t.Cleanup(func() { testcheck.Check(t, other.Close()) })
				store = other
			}
			testcheck.ErrorIs(t, owner.Update(t.Context(), func(ctx context.Context, tx sqlite.Executor) error {
				_, err := tx.ExecContext(ctx, `INSERT INTO facts VALUES ('original authority')`)
				return err
			}), nil, "replacing the caller's Store changed an issued Owner")
			testcheck.ErrorIs(t, reservation.Record(t.Context(), []byte("original receipt")), nil, "replacing the caller's Store changed an issued reservation")
			if copied.ID() != id || copied.Epoch() != epoch || copied.Admission() != admission {
				t.Fatal("copy lost its original authority identity")
			}
			var fact string
			if err := copied.Read(t.Context(), func(reader sqlite.Reader) error {
				return reader.QueryRowContext(t.Context(), `SELECT value FROM facts`).Scan(&fact)
			}); err != nil || fact != "original authority" {
				t.Fatalf("copy lost the original database: %q, %v", fact, err)
			}
			if receipt, err := copied.RealmReceipt(t.Context(), "original-operation"); err != nil || string(receipt) != "original receipt" {
				t.Fatalf("copy lost the original receipt: %q, %v", receipt, err)
			}
			testcheck.NoError(t, copied.Close())
			testcheck.ErrorIs(t, owner.Update(t.Context(), func(context.Context, sqlite.Executor) error {
				t.Fatal("issued capability outlived its original authority")
				return nil
			}), frame.ErrClosed, "closed authority admitted an issued capability")
			testcheck.ErrorIs(t, store.Close(), nil, "zero handle retained another authority")
		})
	}
}

func TestRebindingAnOwnerHandlePreservesTheRegisteredAuthority(t *testing.T) {
	admission := framehost.NewAdmission()
	dependency := framehost.ReleaseRef{InstallationID: "provider", Release: value.Hash([]byte("original provider"))}
	store, err := sqlite.Open(t.Context(), sqlite.Config{
		Path: filepath.Join(t.TempDir(), "owner-capability.db"), Admission: admission,
		Owners: []sqlite.OwnerSchema{
			{ID: "retained", References: func(context.Context, sqlite.Reader, framehost.InstallationID) ([]value.Digest, error) {
				return []value.Digest{dependency.Release}, nil
			}},
			{ID: "unretained", References: func(context.Context, sqlite.Reader, framehost.InstallationID) ([]value.Digest, error) {
				return nil, nil
			}},
		},
	})
	testcheck.NoError(t, err)
	defer store.Close()
	owner, err := store.Owner("retained")
	testcheck.NoError(t, err)
	other, err := store.Owner("unretained")
	testcheck.NoError(t, err)
	handle := &owner
	testcheck.NoError(t, admission.RegisterUseOwner(handle.UseOwner()))
	testcheck.ErrorIs(t, admission.CheckUnused(t.Context(), dependency.InstallationID), framehost.ErrInUse, "fixture did not retain the original provider")
	owner = other
	testcheck.Equal(t, owner.ID(), "unretained", "caller could not rebind its local capability")
	original, err := store.Owner("retained")
	testcheck.NoError(t, err)
	testcheck.Equal(t, original.ID(), "retained", "rebound handle rewrote the Store's original owner")
	testcheck.ErrorIs(t, admission.CheckUnused(t.Context(), dependency.InstallationID), framehost.ErrInUse, "rebound handle discarded the registered owner's retained dependency")
	issued, err := original.Prepare(t.Context(), []byte("original owner request"))
	if err != nil || issued.Owner != "retained" {
		t.Fatalf("original lookup issued another owner's intent: %+v %v", issued, err)
	}
}

func TestZeroOwnerRefusesEveryOperation(t *testing.T) {
	var owner sqlite.Owner
	testcheck.Equal(t, owner.ID(), "", "zero owner invented a registered identity")
	testcheck.ErrorIs(t, framehost.NewAdmission().RegisterUseOwner(owner.UseOwner()), frame.ErrInvalid, "zero owner entered the retained-use registry")
	id := sqlite.SubmissionID{Store: "store", Owner: "owner", Sequence: 1}
	request := []byte("original request")
	mutation := func(context.Context, sqlite.Executor) ([]byte, error) {
		t.Error("zero owner ran a mutation")
		return nil, nil
	}
	for _, operation := range []struct {
		name string
		call func() error
	}{
		{"held", func() error { _, err := owner.Held(t.Context(), "provider"); return err }},
		{"prepare", func() error { _, err := owner.Prepare(t.Context(), request); return err }},
		{"prepare under", func() error { _, err := owner.PrepareUnder(t.Context(), request); return err }},
		{"commit", func() error { _, err := owner.Commit(t.Context(), id, request, mutation, nil); return err }},
		{"commit under", func() error { _, err := owner.CommitUnder(t.Context(), id, request, mutation, nil); return err }},
		{"settlement", func() error { _, err := owner.Settlement(t.Context(), id, request); return err }},
		{"recover prepared", func() error { return owner.RecoverPrepared(t.Context()) }},
		{"pending", func() error { _, err := owner.Pending(t.Context()); return err }},
		{"confirm", func() error { return owner.Confirm(t.Context(), id) }},
		{"retain evidence", func() error { return owner.RetainEvidence(t.Context(), id, "holder") }},
		{"release evidence", func() error { return owner.ReleaseEvidence(t.Context(), id, "holder") }},
		{"compact", func() error { return owner.Compact(t.Context(), 1) }},
		{"compact settled", func() error { return owner.CompactSettled(t.Context()) }},
		{"compact settled under", func() error { return owner.CompactSettledUnder(t.Context()) }},
		{"update", func() error {
			return owner.Update(t.Context(), func(context.Context, sqlite.Executor) error {
				t.Error("zero owner ran an update")
				return nil
			})
		}},
	} {
		t.Run(operation.name, func(t *testing.T) {
			defer func() {
				if recovered := recover(); recovered != nil {
					t.Errorf("zero owner panicked instead of refusing admission: %v", recovered)
				}
			}()
			testcheck.ErrorIs(t, operation.call(), frame.ErrInvalid, "zero owner was not refused at the boundary")
		})
	}
}

func TestUseReleasePersistsOriginalCloseWithoutDiagnostics(t *testing.T) {
	const requestBytes = 4096
	admission := framehost.NewAdmission()
	store, err := sqlite.Open(t.Context(), sqlite.Config{Path: filepath.Join(t.TempDir(), "state.sqlite"), Admission: admission, MaxRequestBytes: requestBytes})
	testcheck.NoError(t, err)
	t.Cleanup(func() { testcheck.Check(t, store.Close()) })
	host, err := framehost.New(t.Context(), framehost.Config{Authority: store})
	testcheck.NoError(t, err)
	owner := frame.NewLifetime(context.Background())
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if outcome, err := owner.Close(ctx); !outcome.Released {
			t.Errorf("application did not release: %v", err)
		}
		if outcome, err := host.Close(ctx); !outcome.Released {
			t.Errorf("Host did not release: %v", err)
		}
	})
	contract, err := framehost.NewContract[string]("value", "1")
	testcheck.NoError(t, err)
	testcheck.NoError(t, host.Register(contract))
	plugin, err := framehost.Define(framehost.Definition{Revision: value.Hash(nil), Units: []framehost.Unit{{
		Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo, Exports: []framehost.ExportDeclaration{{Name: "value", Contract: contract.Ref()}}},
		Setup: func(context.Context, framehost.Setup) ([]framehost.ExportValue, error) {
			return []framehost.ExportValue{framehost.Export("value", contract).Value("value")}, nil
		},
	}}})
	testcheck.NoError(t, err)
	_, err = host.Install(t.Context(), framehost.InstallationConfig{ID: "provider", Plugin: plugin, Enabled: true})
	testcheck.NoError(t, err)
	const realm framehost.RealmID = "application"
	root := framehost.ExportRef{InstallationID: "provider", Release: plugin.Revision(), UnitID: "main", Export: "value", Contract: contract.Ref()}
	_, err = host.ActivateIn(t.Context(), realm, root)
	testcheck.NoError(t, err)
	plan, err := host.PlanWith(t.Context(), realm, nil, root)
	testcheck.NoError(t, err)
	scope, err := admission.OpenScope(t.Context(), "scope")
	testcheck.NoError(t, err)
	testcheck.NoError(t, host.WithUse(t.Context(), scope, plan, func(local framehost.Use) error {
		_, err := store.Use(t.Context(), local.ID())
		testcheck.ErrorIs(t, err, sql.ErrNoRows, "host-owned callback created an execution approval")
		return nil
	}))
	use, err := host.Acquire(t.Context(), plan, framehost.UseConfig{Owner: owner, Scope: scope, ExecutionID: "execution"})
	testcheck.NoError(t, err)
	for range 3 {
		_, err := use.Lifetime().Own(frame.Resource{Name: strings.Repeat("name", 1<<19), Close: func(context.Context) (frame.ReleaseState, error) {
			return frame.ResourceReleased, errors.New(strings.Repeat("diagnostic", 1<<10))
		}})
		testcheck.NoError(t, err)
	}
	outcome, err := use.Lifetime().Close(t.Context())
	if !outcome.Released || !errors.Is(err, frame.ErrCloseFailed) {
		t.Fatalf("local release did not retain its diagnostics: released=%t error=%v", outcome.Released, err)
	}
	encoded, err := json.Marshal(outcome)
	if err != nil || len(encoded) <= requestBytes {
		t.Fatalf("diagnostic fixture did not exceed request budget: bytes=%d error=%v", len(encoded), err)
	}
	retired, err := use.WaitRetired(t.Context())
	if !retired.Released || errors.Is(err, frame.ErrCapacity) || admission.RecoveryError() != nil {
		t.Fatalf("diagnostics blocked durable retirement: released=%t error=%v recovery=%v", retired.Released, err, admission.RecoveryError())
	}
	record, err := store.Use(t.Context(), use.ID())
	if err != nil || !record.Released() || record.Proof == nil || record.Proof.Host == nil || record.Proof.Host.CloseID != outcome.ID {
		t.Fatalf("durable release lost its original Close: %+v %v", record, err)
	}
	testcheck.ErrorIs(t, store.SettleUse(t.Context(), record.Approval, *record.Proof.Host), nil, "original release did not replay")
	testcheck.ErrorIs(t, store.SettleUse(t.Context(), record.Approval, frame.ReleaseProof{CloseID: outcome.ID + 1}), sqlite.ErrConflict, "another Close replaced original release")
}

func submissionInterruptionStore(t *testing.T) (sqlite.Store, sqlite.Owner, framehost.Admission) {
	t.Helper()
	admission := framehost.NewAdmission()
	store, err := sqlite.Open(t.Context(), sqlite.Config{
		Path: filepath.Join(t.TempDir(), "submission-interruption.db"), Admission: admission,
		Owners: []sqlite.OwnerSchema{{
			ID: "tasks", Statements: []string{`CREATE TABLE task_records(id TEXT PRIMARY KEY)`},
			References: func(context.Context, sqlite.Reader, framehost.InstallationID) ([]value.Digest, error) {
				return nil, nil
			},
		}},
	})
	testcheck.NoError(t, err)
	t.Cleanup(func() { testcheck.Check(t, store.Close()) })
	owner, err := store.Owner("tasks")
	testcheck.NoError(t, err)
	return store, owner, admission
}

func TestSubmissionMutationPanicSettlesTheOriginalRejection(t *testing.T) {
	store, owner, admission := submissionInterruptionStore(t)
	request := []byte("original task")
	id, err := owner.Prepare(t.Context(), request)
	testcheck.NoError(t, err)
	mutations := 0
	cause := errors.New("original mutation interrupted")
	func() {
		defer func() {
			if recovered, _ := recover().(error); !errors.Is(recovered, cause) {
				t.Fatalf("original mutation panic changed: %v", recovered)
			}
		}()
		_, _ = owner.Commit(t.Context(), id, request, func(ctx context.Context, tx sqlite.Executor) ([]byte, error) {
			mutations++
			if _, err := tx.ExecContext(ctx, `INSERT INTO task_records VALUES('original')`); err != nil {
				t.Error(err)
			}
			panic(cause)
		}, nil)
	}()
	settled, err := owner.Settlement(t.Context(), id, request)
	if err != nil || settled.State != framehost.NotCommitted || !settled.Synchronized {
		t.Errorf("abandoned mutation did not settle its original rejection: %+v %v", settled, err)
	}
	var records int
	if err := store.Read(t.Context(), func(tx sqlite.Reader) error {
		return tx.QueryRowContext(t.Context(), `SELECT count(*) FROM task_records`).Scan(&records)
	}); err != nil || records != 0 {
		t.Fatalf("interrupted original write-set did not roll back: count=%d error=%v", records, err)
	}
	testcheck.ErrorIs(t, admission.RecoveryError(), nil, "confirmed rollback retained unknown commit debt")
	settled, err = owner.Commit(t.Context(), id, request, func(context.Context, sqlite.Executor) ([]byte, error) {
		mutations++
		return []byte("replacement evidence"), nil
	}, nil)
	if err != nil || settled.State != framehost.NotCommitted || mutations != 1 {
		t.Fatalf("original intent authorized another mutation: calls=%d settlement=%+v error=%v", mutations, settled, err)
	}
}

type receiptModules struct{}

func (receiptModules) Module(context.Context, framehost.UnitBinding) (browser.Artifact, error) {
	return browser.Artifact{}, framehost.ErrUnavailable
}

type receiptBridge struct {
	store       sqlite.Store
	bridge      *browser.Bridge
	credentials browser.Credentials
	point       framehost.ContractRef
}

func openReceiptBridge(t *testing.T) receiptBridge {
	t.Helper()
	admission := framehost.NewAdmission()
	store, err := sqlite.Open(t.Context(), sqlite.Config{Path: filepath.Join(t.TempDir(), "receipt.db"), Admission: admission})
	testcheck.NoError(t, err)
	host, err := framehost.New(context.Background(), framehost.Config{Authority: store})
	testcheck.NoError(t, err)
	t.Cleanup(func() {
		if result, err := host.Close(context.Background()); err != nil || !result.Released {
			t.Errorf("Host cleanup: %+v, %v", result, err)
		}
		testcheck.Check(t, store.Close())
	})
	point, err := framehost.NewPoint[struct{}, browser.Object]("test.receipt", "1")
	testcheck.NoError(t, err)
	testcheck.NoError(t, host.Register(point))
	bridge, err := browser.NewBridge(t.Context(), browser.BridgeConfig{Host: host, Source: receiptModules{}, Points: []framehost.ContractRef{point.Ref()}, MaxPending: 1, MaxRealms: 2})
	testcheck.NoError(t, err)
	credentials, err := bridge.OpenRealm(t.Context(), "realm", "0123456789abcdef0123456789abcdef")
	testcheck.NoError(t, err)
	return receiptBridge{store, bridge, credentials, point.Ref()}
}

func TestOpenRealmReplaysItsResidentAfterCommitAcknowledgementLoss(t *testing.T) {
	e := openReceiptBridge(t)
	lost := errors.New("realm registration acknowledgement lost")
	var registered, interrupted atomic.Bool
	sqlite.InstallRealmReceiptFault(t, e.store, nil, func(statement string) error {
		if strings.HasPrefix(statement, "INSERT INTO frame_realms") {
			registered.Store(true)
		}
		if statement == "COMMIT" && registered.Load() && interrupted.CompareAndSwap(false, true) {
			return lost
		}
		return nil
	})
	const operationID = "interrupted-opening"
	const resumeToken = "fedcba9876543210fedcba9876543210"
	if _, err := e.bridge.OpenRealm(t.Context(), operationID, resumeToken); !errors.Is(err, lost) || !errors.Is(err, sqlite.ErrIndeterminate) {
		t.Fatalf("original registration failure was lost: %v", err)
	}
	_, err := e.bridge.OpenRealm(t.Context(), "other-opening", resumeToken)
	testcheck.ErrorIs(t, err, frame.ErrCapacity, "unconfirmed opening lost its reserved slot")
	_, err = e.bridge.OpenRealm(t.Context(), operationID, strings.Repeat("x", len(resumeToken)))
	testcheck.ErrorIs(t, err, framehost.ErrFenced, "another credential settled the original opening")
	stored, err := e.store.RealmOperation(t.Context(), operationID)
	testcheck.NoError(t, err)
	credentials, err := e.bridge.OpenRealm(t.Context(), operationID, resumeToken)
	if err != nil || credentials.Realm != (browser.Realm{ID: stored.ID, Epoch: stored.Epoch}) {
		t.Fatalf("retry lost the original Realm: %+v, %v", credentials.Realm, err)
	}
	_, err = e.bridge.Snapshot(t.Context(), credentials.Token, browser.SnapshotRequest{OperationID: "live-capture", Points: []string{e.point.Name}})
	testcheck.ErrorIs(t, err, nil, "original Realm could not admit work after replay")
	testcheck.NoError(t, e.bridge.SealRealm(t.Context(), credentials.Token))
	credentials, err = e.bridge.OpenRealm(t.Context(), operationID, resumeToken)
	testcheck.NoError(t, err)
	_, err = e.bridge.Snapshot(t.Context(), credentials.Token, browser.SnapshotRequest{OperationID: "sealed-capture", Points: []string{e.point.Name}})
	testcheck.ErrorIs(t, err, framehost.ErrFenced, "retry reopened the sealed Realm")
	_, err = e.bridge.OpenRealm(t.Context(), "other-opening", resumeToken)
	testcheck.ErrorIs(t, err, nil, "sealed Realm retained the original slot")
}

func TestOpenRealmReleasesItsSlotAfterConfirmedRollback(t *testing.T) {
	e := openReceiptBridge(t)
	refusal := errors.New("realm registration could not commit")
	var registered, interrupted atomic.Bool
	sqlite.InstallRealmReceiptFault(t, e.store, func(statement string) error {
		if statement == "COMMIT" && registered.Load() && interrupted.CompareAndSwap(false, true) {
			return refusal
		}
		return nil
	}, func(statement string) error {
		if strings.HasPrefix(statement, "INSERT INTO frame_realms") {
			registered.Store(true)
		}
		return nil
	})
	const resumeToken = "fedcba9876543210fedcba9876543210"
	if _, err := e.bridge.OpenRealm(t.Context(), "rolled-back-opening", resumeToken); !errors.Is(err, refusal) || errors.Is(err, sqlite.ErrIndeterminate) {
		t.Fatalf("confirmed rollback was not reported: %v", err)
	}
	_, err := e.bridge.OpenRealm(t.Context(), "other-opening", resumeToken)
	testcheck.ErrorIs(t, err, nil, "confirmed rollback retained the original slot")
}

func TestArchivedSnapshotCanBeObservedWithoutTheWriteSlot(t *testing.T) {
	e := openReceiptBridge(t)
	request := browser.SnapshotRequest{OperationID: "original", Points: []string{e.point.Name}}
	original, err := e.bridge.Snapshot(t.Context(), e.credentials.Token, request)
	testcheck.NoError(t, err)
	writeUnavailable := errors.New("writer slot unavailable")
	sqlite.InstallRealmReceiptFault(t, e.store, func(statement string) error {
		if statement == "BEGIN IMMEDIATE" {
			return writeUnavailable
		}
		return nil
	}, nil)
	observed, err := e.bridge.Snapshot(t.Context(), e.credentials.Token, request)
	if err != nil || observed.ID != original.ID || len(observed.Points) != 1 {
		t.Fatalf("observer needed a writer to read the original capture: %+v %v", observed, err)
	}
	testcheck.ErrorIs(t, e.bridge.CloseSnapshot(t.Context(), e.credentials.Token, "new-close"), writeUnavailable, "new receipt did not require the writer")
}

func TestSnapshotClosesItsOriginalIdentityAfterReservationCommitFailure(t *testing.T) {
	for _, test := range []struct {
		name            string
		committed       bool
		blockSettlement bool
	}{
		{name: "rollback"},
		{name: "committed", committed: true},
		{name: "unknown settlement", committed: true, blockSettlement: true},
	} {
		for _, closeFirst := range []bool{false, true} {
			name := test.name + "/capture"
			if closeFirst {
				name = test.name + "/close"
			}
			t.Run(name, func(t *testing.T) {
				e := openReceiptBridge(t)
				lost := errors.New("receipt commit acknowledgement lost")
				unavailable := errors.New("receipt settlement unavailable")
				var armed, interrupted, blocked atomic.Bool
				before := func(statement string) error {
					if blocked.Load() && statement == "BEGIN IMMEDIATE" {
						return unavailable
					}
					if !test.committed && statement == "COMMIT" && armed.Load() && interrupted.CompareAndSwap(false, true) {
						return lost
					}
					return nil
				}
				after := func(statement string) error {
					if strings.HasPrefix(statement, "INSERT INTO frame_realm_receipts") {
						armed.Store(true)
					}
					if test.committed && statement == "COMMIT" && armed.Load() && interrupted.CompareAndSwap(false, true) {
						blocked.Store(test.blockSettlement)
						return lost
					}
					return nil
				}
				sqlite.InstallRealmReceiptFault(t, e.store, before, after)
				request := browser.SnapshotRequest{OperationID: "original", Points: []string{e.point.Name}}
				var err error
				if closeFirst {
					err = e.bridge.CloseSnapshot(t.Context(), e.credentials.Token, request.OperationID)
				} else {
					_, err = e.bridge.Snapshot(t.Context(), e.credentials.Token, request)
				}
				testcheck.ErrorIs(t, err, lost, "original failure was lost")
				if test.blockSettlement {
					testcheck.ErrorIs(t, e.bridge.CloseSnapshot(t.Context(), e.credentials.Token, request.OperationID), unavailable, "unknown reservation was abandoned")
					blocked.Store(false)
				}
				testcheck.ErrorIs(t, e.bridge.CloseSnapshot(t.Context(), e.credentials.Token, request.OperationID), nil, "original snapshot could not close")
				receipt, err := e.store.RealmReceipt(t.Context(), request.OperationID)
				if err != nil {
					t.Fatalf("closure has no original receipt: %v", err)
				}
				expected := frame.ErrClosed
				if test.committed && !closeFirst {
					expected = sqlite.ErrIndeterminate
				}
				for range 2 {
					captured, err := e.bridge.Snapshot(t.Context(), e.credentials.Token, request)
					if !errors.Is(err, expected) || captured.ID != "" {
						t.Fatalf("closed original operation recaptured: %+v, %v", captured, err)
					}
					testcheck.NoError(t, e.bridge.CloseSnapshot(t.Context(), e.credentials.Token, request.OperationID))
				}
				if repeated, err := e.store.RealmReceipt(t.Context(), request.OperationID); err != nil || !bytes.Equal(repeated, receipt) {
					t.Fatalf("replay rewrote the original receipt: %q, %v", repeated, err)
				}
				fresh := browser.SnapshotRequest{OperationID: "fresh", Points: request.Points}
				_, err = e.bridge.Snapshot(t.Context(), e.credentials.Token, fresh)
				testcheck.ErrorIs(t, err, nil, "settled original operation retained live capacity")
				testcheck.NoError(t, e.bridge.CloseSnapshot(t.Context(), e.credentials.Token, fresh.OperationID))
			})
		}
	}
}

type snapshotWaitContext struct {
	context.Context
	entered chan struct{}
	once    sync.Once
}

func (c *snapshotWaitContext) Done() <-chan struct{} {
	c.once.Do(func() { close(c.entered) })
	return c.Context.Done()
}

func TestConcurrentSnapshotCloseClaimsARolledBackReservation(t *testing.T) {
	e := openReceiptBridge(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	lost := errors.New("receipt commit was refused")
	committing, resume := make(chan struct{}), make(chan struct{})
	var release sync.Once
	defer release.Do(func() { close(resume) })
	var armed, interrupted atomic.Bool
	sqlite.InstallRealmReceiptFault(t, e.store, func(statement string) error {
		if statement == "COMMIT" && armed.Load() && interrupted.CompareAndSwap(false, true) {
			close(committing)
			<-resume
			return lost
		}
		return nil
	}, func(statement string) error {
		if strings.HasPrefix(statement, "INSERT INTO frame_realm_receipts") {
			armed.Store(true)
		}
		return nil
	})
	request := browser.SnapshotRequest{OperationID: "original", Points: []string{e.point.Name}}
	captured := make(chan error, 1)
	go func() {
		_, err := e.bridge.Snapshot(ctx, e.credentials.Token, request)
		captured <- err
	}()
	testcheck.Await(t, ctx, committing, "committing")
	closing := &snapshotWaitContext{Context: ctx, entered: make(chan struct{})}
	closed := make(chan error, 1)
	go func() { closed <- e.bridge.CloseSnapshot(closing, e.credentials.Token, request.OperationID) }()
	testcheck.Await(t, ctx, closing.entered, "closing.entered")
	release.Do(func() { close(resume) })
	testcheck.ErrorIs(t, <-captured, lost, "capture lost its rollback")
	testcheck.ErrorIs(t, <-closed, nil, "joined close could not claim its original identity")
	if snapshot, err := e.bridge.Snapshot(ctx, e.credentials.Token, request); !errors.Is(err, frame.ErrClosed) || snapshot.ID != "" {
		t.Fatalf("acknowledged close allowed recapture: %+v, %v", snapshot, err)
	}
}
