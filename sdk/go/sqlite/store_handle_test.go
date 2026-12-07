package sqlite_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go"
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
			if err := owner.Update(t.Context(), func(ctx context.Context, tx sqlite.Executor) error {
				_, err := tx.ExecContext(ctx, `INSERT INTO facts VALUES ('original authority')`)
				return err
			}); err != nil {
				t.Fatalf("replacing the caller's Store changed an issued Owner: %v", err)
			}
			if err := reservation.Record(t.Context(), []byte("original receipt")); err != nil {
				t.Fatalf("replacing the caller's Store changed an issued reservation: %v", err)
			}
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
			if err := store.Close(); err != nil {
				t.Fatalf("zero handle retained another authority: %v", err)
			}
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
	if owner.ID() != "unretained" {
		t.Fatal("caller could not rebind its local capability")
	}
	original, err := store.Owner("retained")
	testcheck.NoError(t, err)
	if original.ID() != "retained" {
		t.Errorf("rebound handle rewrote the Store's original owner: %q", original.ID())
	}
	testcheck.ErrorIs(t, admission.CheckUnused(t.Context(), dependency.InstallationID), framehost.ErrInUse, "rebound handle discarded the registered owner's retained dependency")
	issued, err := original.Prepare(t.Context(), []byte("original owner request"))
	if err != nil || issued.Owner != "retained" {
		t.Fatalf("original lookup issued another owner's intent: %+v %v", issued, err)
	}
}

func TestZeroOwnerRefusesEveryOperation(t *testing.T) {
	var owner sqlite.Owner
	if owner.ID() != "" {
		t.Fatal("zero owner invented a registered identity")
	}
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
	if err := store.SettleUse(t.Context(), record.Approval, *record.Proof.Host); err != nil {
		t.Fatalf("original release did not replay: %v", err)
	}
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
	if err := admission.RecoveryError(); err != nil {
		t.Fatalf("confirmed rollback retained unknown commit debt: %v", err)
	}
	settled, err = owner.Commit(t.Context(), id, request, func(context.Context, sqlite.Executor) ([]byte, error) {
		mutations++
		return []byte("replacement evidence"), nil
	}, nil)
	if err != nil || settled.State != framehost.NotCommitted || mutations != 1 {
		t.Fatalf("original intent authorized another mutation: calls=%d settlement=%+v error=%v", mutations, settled, err)
	}
}
