package sqlite

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	"github.com/Tangerg/frame/sdk/go/value"
)

func TestReopenedCatalogRequiresRestorationBeforeInstalling(t *testing.T) {
	ctx := t.Context()
	config := Config{Path: filepath.Join(t.TempDir(), "installations.db"), Admission: framehost.NewAdmission()}
	store, err := Open(ctx, config)
	testcheck.NoError(t, err)
	t.Cleanup(func() { testcheck.Check(t, store.Close()) })
	plugin, err := framehost.Define(framehost.Definition{Revision: value.Hash(nil)})
	testcheck.NoError(t, err)
	original, err := framehost.New(ctx, framehost.Config{Authority: store})
	testcheck.NoError(t, err)
	first, err := original.Install(ctx, framehost.InstallationConfig{ID: "first", Plugin: plugin, Enabled: true})
	testcheck.NoError(t, err)
	_, err = original.Close(ctx)
	testcheck.NoError(t, err)
	testcheck.NoError(t, store.Close())
	config.Admission = framehost.NewAdmission()
	reopened, err := Open(ctx, config)
	testcheck.NoError(t, err)
	t.Cleanup(func() { testcheck.Check(t, reopened.Close()) })
	host, err := framehost.New(ctx, framehost.Config{Authority: reopened})
	testcheck.NoError(t, err)
	t.Cleanup(func() { _, _ = host.Close(context.Background()) })
	second := framehost.InstallationConfig{ID: "second", Plugin: plugin}
	_, err = host.Install(ctx, second)
	testcheck.ErrorIs(t, err, framehost.ErrRecoveryRequired, "reopened Host advanced an empty catalog")
	testcheck.ErrorIs(t, host.Restore(ctx, nil), framehost.ErrUnavailable, "restoration accepted a missing definition")
	_, err = host.Install(ctx, second)
	testcheck.ErrorIs(t, err, framehost.ErrRecoveryRequired, "refused restoration reopened admission")
	testcheck.NoError(t, host.Restore(ctx, []*framehost.Plugin{plugin}))
	restored, ok := host.Installation(first.ID)
	if !ok || !restored.Enabled || restored.Release != first.Release {
		t.Fatalf("original installation missing after restoration: %+v", restored)
	}
	testcheck.NoError(t, config.Admission.Recover(ctx, func(context.Context) error { return nil }))
	_, err = host.Install(ctx, second)
	testcheck.NoError(t, err)
}

func TestInstallationConfigurationUsesTheRawByteLimit(t *testing.T) {
	ctx := t.Context()
	const limit = 128
	store, err := Open(ctx, Config{Path: filepath.Join(t.TempDir(), "installations.db"), Admission: framehost.NewAdmission(), MaxRequestBytes: limit})
	testcheck.NoError(t, err)
	t.Cleanup(func() { testcheck.Check(t, store.Close()) })
	host, err := framehost.New(ctx, framehost.Config{Authority: store})
	testcheck.NoError(t, err)
	defer host.Close(context.Background())
	plugin, err := framehost.Define(framehost.Definition{Revision: value.Hash(nil)})
	testcheck.NoError(t, err)
	const id framehost.InstallationID = "worker"
	_, err = host.Install(ctx, framehost.InstallationConfig{ID: id, Plugin: plugin})
	testcheck.NoError(t, err)
	configuration := bytes.Repeat([]byte{0x00, 0xff}, limit/2)
	testcheck.NoError(t, host.Replace(ctx, id, plugin, configuration, nil))
	err = host.Replace(ctx, id, plugin, append(configuration, 0), nil)
	testcheck.ErrorIs(t, err, frame.ErrCapacity, "oversized replacement crossed the byte limit")
	records, err := store.Installations(ctx)
	if err != nil || len(records) != 1 || !bytes.Equal(records[0].Configuration, configuration) {
		t.Fatalf("raw configuration was changed: records=%+v, error=%v", records, err)
	}
	testcheck.NoError(t, host.Replace(ctx, id, plugin, []byte{}, nil))
	testcheck.NoError(t, host.Uninstall(ctx, id, nil))
}

func TestInstallationWriteRejectsEachChangedOriginalField(t *testing.T) {
	ctx := t.Context()
	admission := framehost.NewAdmission()
	config := testConfig(filepath.Join(t.TempDir(), "installations.db"), admission)
	config.Owners[0].ProjectInstallation = func(ctx context.Context, tx Executor, change framehost.InstallationChange) error {
		_, err := insertFaultDocument(ctx, tx, change.After.ID.String())
		return err
	}
	store, err := Open(ctx, config)
	testcheck.NoError(t, err)
	t.Cleanup(func() { testcheck.Check(t, store.Close()) })
	original := framehost.InstallationRecord{ID: "worker", Release: value.Hash([]byte("first")), Configuration: []byte{0, 0xff}, Enabled: true}
	commit := func(change framehost.InstallationChange, want framehost.CommitState) error {
		t.Helper()
		return admission.Admit(ctx, func(admitted context.Context) error {
			state, err := store.CommitInstallation(admitted, change)
			testcheck.Equal(t, state, want, "installation commit state")
			return err
		})
	}
	testcheck.NoError(t, commit(framehost.InstallationChange{After: &original}, framehost.Committed))
	for _, alter := range []func(*framehost.InstallationRecord){
		func(record *framehost.InstallationRecord) { record.Release = value.Hash(nil) },
		func(record *framehost.InstallationRecord) { record.Configuration = nil },
		func(record *framehost.InstallationRecord) { record.Enabled = false },
	} {
		stale := original.Clone()
		alter(&stale)
		err := commit(framehost.InstallationChange{Before: &stale, After: &original}, framehost.NotCommitted)
		testcheck.ErrorIs(t, err, framehost.ErrStaleBinding, "stale original reached the business projection")
	}
	assertFaultDocumentCount(t, store, 1)
}

// An owner commits its own writes with each transition, so the caller's intent
// reaches the projection inside the transaction and a refusal rolls both back.
func TestTransitionIntentReachesTheOwnerProjection(t *testing.T) {
	admission := framehost.NewAdmission()
	config := testConfig(filepath.Join(t.TempDir(), "installations.db"), admission)
	refused := errors.New("owner refused")
	config.Owners[0].ProjectInstallation = func(ctx context.Context, tx Executor, change framehost.InstallationChange) error {
		intent, ok := change.Intent.(string)
		if !ok {
			return refused
		}
		_, err := insertFaultDocument(ctx, tx, intent)
		return err
	}
	store, err := Open(t.Context(), config)
	testcheck.NoError(t, err)
	t.Cleanup(func() { testcheck.Check(t, store.Close()) })
	host, err := framehost.New(t.Context(), framehost.Config{Authority: store})
	testcheck.NoError(t, err)
	defer host.Close(context.Background())
	plugin, err := framehost.Define(framehost.Definition{Revision: value.Hash(nil)})
	testcheck.NoError(t, err)
	ctx := t.Context()
	_, err = host.Install(ctx, framehost.InstallationConfig{ID: "worker", Plugin: plugin})
	testcheck.ErrorIs(t, err, refused, "transition without the owner's intent")
	if _, found := host.Installation("worker"); found {
		t.Fatal("refused projection left the installation committed")
	}
	_, err = host.Install(ctx, framehost.InstallationConfig{ID: "worker", Plugin: plugin, Intent: "install"})
	testcheck.NoError(t, err)
	testcheck.NoError(t, host.Enable(ctx, "worker", "enable"))
	testcheck.NoError(t, host.Disable(ctx, "worker", "disable"))
	testcheck.NoError(t, host.Replace(ctx, "worker", plugin, []byte("next"), "replace"))
	testcheck.NoError(t, host.Uninstall(ctx, "worker", "uninstall"))
	assertFaultDocumentCount(t, store, 5)
}

func TestCanceledInstallationRollsBackItsBusinessProjection(t *testing.T) {
	admission := framehost.NewAdmission()
	config := testConfig(filepath.Join(t.TempDir(), "installations.db"), admission)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	config.Owners[0].ProjectInstallation = func(ctx context.Context, tx Executor, change framehost.InstallationChange) error {
		_, err := insertFaultDocument(ctx, tx, change.After.ID.String())
		cancel()
		return err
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
	_, err = host.Install(ctx, installation)
	testcheck.ErrorIs(t, err, context.Canceled, "original cancellation was lost")
	assertFaultDocumentCount(t, store, 0)
	records, err := store.Installations(t.Context())
	if err != nil || len(records) != 0 {
		t.Fatalf("canceled installation retained facts: records=%v error=%v", records, err)
	}
	if admission.RecoveryError() != nil {
		t.Fatalf("known rejection fenced the Host: %v", admission.RecoveryError())
	}
	_, err = host.Install(t.Context(), installation)
	testcheck.NoError(t, err)
	assertFaultDocumentCount(t, store, 1)
}

func TestInstallationCompletesProjectionAfterCommitCancelsTheCaller(t *testing.T) {
	store, _, admission := testStore(t)
	host, err := framehost.New(t.Context(), framehost.Config{Authority: store})
	testcheck.NoError(t, err)
	defer host.Close(context.Background())
	plugin, err := framehost.Define(framehost.Definition{Revision: value.Hash(nil)})
	testcheck.NoError(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	installTransactionFault(t, store, transactionFault{afterExec: func(statement string) error {
		if statement == "COMMIT" {
			cancel()
		}
		return nil
	}})
	_, err = host.Install(ctx, framehost.InstallationConfig{ID: "committed", Plugin: plugin})
	testcheck.NoError(t, err)
	testcheck.ErrorIs(t, ctx.Err(), context.Canceled, "SQLite commit did not cancel the caller")
	testcheck.NoError(t, admission.RecoveryError())
	_, err = host.Install(t.Context(), framehost.InstallationConfig{ID: "another", Plugin: plugin})
	testcheck.NoError(t, err)
}

func TestRecoveredInstallationEnableAdvancesOriginalAuthority(t *testing.T) {
	store, _, admission := testStore(t)
	host, err := framehost.New(t.Context(), framehost.Config{Authority: store})
	testcheck.NoError(t, err)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_, _ = host.Close(ctx)
	})
	var setups atomic.Int64
	plugin, err := framehost.Define(framehost.Definition{Revision: value.Hash([]byte("original-enable")), Units: []framehost.Unit{{
		Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo},
		Setup: func(context.Context, framehost.Setup) ([]framehost.ExportValue, error) {
			setups.Add(1)
			return nil, nil
		},
	}}})
	testcheck.NoError(t, err)
	const installation framehost.InstallationID = "original-enable"
	_, err = host.Install(t.Context(), framehost.InstallationConfig{ID: installation, Plugin: plugin, Enabled: true})
	testcheck.NoError(t, err)
	testcheck.NoError(t, host.Disable(t.Context(), installation, nil))
	var lostAck atomic.Bool
	ackLost := errors.New("test: enable COMMIT acknowledgement was lost")
	installTransactionFault(t, store, transactionFault{
		afterExec: func(statement string) error {
			if statement == "COMMIT" && lostAck.CompareAndSwap(false, true) {
				return ackLost
			}
			return nil
		},
	})
	enableErr := host.Enable(t.Context(), installation, nil)
	if framehost.InstallationConclusion(enableErr) != framehost.CommitIndeterminate || !errors.Is(enableErr, ackLost) {
		t.Fatalf("expected committed enable with unavailable acknowledgement: %v", enableErr)
	}
	records, err := store.Installations(t.Context())
	testcheck.NoError(t, err)
	if len(records) != 1 || !records[0].Enabled {
		t.Fatalf("enable did not actually commit: %+v", records)
	}
	testcheck.NoError(t, host.Restore(t.Context(), []*framehost.Plugin{plugin}))
	testcheck.NoError(t, admission.Recover(t.Context(), func(context.Context) error { return nil }))
	_, err = host.ActivateUnit(t.Context(), "", records[0].Unit("main"))
	testcheck.NoError(t, err)
	testcheck.Equal(t, setups.Load(), 1, "original committed enable did not admit setup")
}

func TestStoreSchemaIdentityComparesInstalledLayoutAndOwnerGrants(t *testing.T) {
	path := filepath.Join(t.TempDir(), "owners.db")
	references := func(context.Context, Reader, framehost.InstallationID) ([]value.Digest, error) {
		return nil, nil
	}
	const left = `CREATE TABLE left_facts(value TEXT CHECK(value <> 'two  spaces'))`
	const formattedLeft = `CREATE TABLE left_facts (
		-- Keep the business predicate.
		value TEXT CHECK (
			value <> 'two  spaces'
		)
	)`
	const right = `CREATE TABLE right_facts (value TEXT)`
	a := OwnerSchema{ID: "a", References: references}
	b := OwnerSchema{ID: "b", References: references}
	a.Statements = []string{left, `INSERT INTO left_facts VALUES('original')`}
	b.Statements = []string{right}
	original, err := Open(t.Context(), Config{Path: path, Admission: framehost.NewAdmission(), Owners: []OwnerSchema{a, b}})
	testcheck.NoError(t, err)
	testcheck.NoError(t, original.Close())

	a.Statements = []string{formattedLeft, `INSERT INTO left_facts VALUES('new seed')`}
	reopened, err := Open(t.Context(), Config{Path: path, Admission: framehost.NewAdmission(), Owners: []OwnerSchema{b, a}})
	testcheck.ErrorIs(t, err, nil, "layout or bootstrap source changed the schema identity")
	testcheck.NoError(t, reopened.Read(t.Context(), func(tx Reader) error {
		var fact string
		if err := tx.QueryRowContext(t.Context(), `SELECT value FROM left_facts`).Scan(&fact); err != nil {
			return err
		}
		if fact != "original" {
			t.Errorf("reopening replayed initialization: %q", fact)
		}
		return nil
	}))
	testcheck.NoError(t, reopened.Close())

	changed := a
	changed.Statements = []string{strings.ReplaceAll(formattedLeft, "two  spaces", "two spaces")}
	swappedA, swappedB := a, b
	swappedA.Statements, swappedB.Statements = b.Statements, a.Statements
	for _, test := range []struct {
		name   string
		owners []OwnerSchema
	}{
		{"changed literal", []OwnerSchema{changed, b}},
		{"reassigned tables", []OwnerSchema{swappedA, swappedB}},
	} {
		t.Run(test.name, func(t *testing.T) {
			store, err := Open(t.Context(), Config{Path: path, Admission: framehost.NewAdmission(), Owners: test.owners})
			if err == nil {
				_ = store.Close()
				t.Fatal("incompatible schema was admitted")
			}
		})
	}
}

// External tests compose the public Bridge with the same real SQLite fault
// boundary as the Store tests, without adding a production injection port.
func InstallRealmReceiptFault(t *testing.T, store Store, before, after func(string) error) {
	t.Helper()
	installTransactionFault(t, store, transactionFault{beforeExec: before, afterExec: after})
}

func TestRealmReceiptReservationRetainsItsOriginalCommitOutcome(t *testing.T) {
	for _, afterCommit := range []bool{false, true} {
		name := "rollback"
		if afterCommit {
			name = "committed"
		}
		t.Run(name, func(t *testing.T) {
			store, _, _ := testStore(t)
			lost := errors.New("receipt commit acknowledgement lost")
			var interrupted atomic.Bool
			fail := func(statement string) error {
				if statement == "COMMIT" && interrupted.CompareAndSwap(false, true) {
					return lost
				}
				return nil
			}
			fault := transactionFault{beforeExec: fail}
			if afterCommit {
				fault = transactionFault{afterExec: fail}
			}
			installTransactionFault(t, store, fault)
			digest := value.Hash([]byte("original request"))
			reservation, err := store.ReserveRealmReceipt(t.Context(), "original", digest, 256)
			if reservation == nil || !errors.Is(err, lost) {
				t.Fatalf("original reservation was lost: %v, %v", reservation, err)
			}
			result := []byte("original result")
			if err := reservation.Record(t.Context(), result); !afterCommit {
				testcheck.ErrorIs(t, err, sql.ErrNoRows, "rolled-back reservation acquired a result")
				_, err := store.ReserveRealmReceipt(t.Context(), "original", value.Hash([]byte("another request")), 256)
				testcheck.NoError(t, err)
				testcheck.ErrorIs(t, reservation.Record(t.Context(), result), ErrConflict, "old handle settled another reservation")
			} else {
				testcheck.ErrorIs(t, err, nil, "committed reservation could not settle")
				if data, err := store.RealmReceipt(t.Context(), "original"); err != nil || !bytes.Equal(data, result) {
					t.Fatalf("original result was not retained: %q, %v", data, err)
				}
			}
		})
	}
}

func TestRealmReceiptReservesItsCompletionBeforeCapacityIsExhausted(t *testing.T) {
	store, err := Open(t.Context(), Config{Path: filepath.Join(t.TempDir(), "history.db"), Admission: framehost.NewAdmission(), MaxRealmHistoryBytes: 258})
	testcheck.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	first, err := store.ReserveRealmReceipt(t.Context(), "first", value.Hash([]byte("first")), 40)
	testcheck.NoError(t, err)
	other, err := store.ReserveRealmReceipt(t.Context(), "other", value.Hash([]byte("other")), 80)
	testcheck.NoError(t, err)
	_, err = store.ReserveRealmReceipt(t.Context(), "first", value.Hash([]byte("another request")), 40)
	testcheck.ErrorIs(t, err, ErrConflict, "pending identity admitted another request")
	_, err = store.ReserveRealmReceipt(t.Context(), "extra", value.Hash([]byte("extra")), 1)
	testcheck.ErrorIs(t, err, frame.ErrCapacity, "unreserved operation exceeded capacity")
	_, err = store.RealmReceipt(t.Context(), "first")
	testcheck.ErrorIs(t, err, sql.ErrNoRows, "reservation became a completed receipt")
	testcheck.ErrorIs(t, first.Record(t.Context(), bytes.Repeat([]byte("x"), 41)), frame.ErrCapacity, "receipt exceeded its admission envelope")
	original := bytes.Repeat([]byte("x"), 40)
	testcheck.ErrorIs(t, first.Record(t.Context(), original), nil, "another reservation prevented accepted completion")
	replayed, err := store.ReserveRealmReceipt(t.Context(), "first", value.Hash([]byte("first")), 40)
	testcheck.ErrorIs(t, err, nil, "replay requested new capacity")
	testcheck.NoError(t, replayed.Record(t.Context(), original))
	testcheck.ErrorIs(t, replayed.Record(t.Context(), []byte("changed")), ErrConflict, "replay changed the original result")
	_, err = store.ReserveRealmReceipt(t.Context(), "first", value.Hash([]byte("first")), 39)
	testcheck.ErrorIs(t, err, ErrConflict, "replay changed the original reservation")
	testcheck.NoError(t, other.Record(t.Context(), []byte("{}")))
	_, err = store.ReserveRealmReceipt(t.Context(), "extra", value.Hash([]byte("extra")), 7)
	testcheck.ErrorIs(t, err, nil, "completion did not return unused envelope bytes")
	_, err = store.ReserveRealmReceipt(t.Context(), "fourth", value.Hash([]byte("fourth")), 1)
	testcheck.ErrorIs(t, err, frame.ErrCapacity, "completed receipts lost their charge")
	data, err := store.RealmReceipt(t.Context(), "first")
	if err != nil || !bytes.Equal(data, original) {
		t.Fatalf("full history prevented observation: %q, %v", data, err)
	}
}

func TestRealmCredentialsShareTheHistoryBudgetAndSurviveEpochRotation(t *testing.T) {
	credential := RealmCredential{ID: "realm", OperationID: "open", ResumeVerifier: value.Hash([]byte("resume secret"))}
	credentialBytes := int64(len(credential.ID) + len(credential.OperationID) + len(credential.ResumeVerifier.String()))
	config := Config{Path: filepath.Join(t.TempDir(), "history.db"), Admission: framehost.NewAdmission(), MaxRealmHistoryBytes: credentialBytes + int64(len(value.Hash([]byte("reply")).String())) + 8}
	store, err := Open(t.Context(), config)
	testcheck.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	if state, err := store.RegisterRealm(t.Context(), credential); state != framehost.Committed || err != nil {
		t.Fatalf("registration: %s, %v", state, err)
	}
	reservation, err := store.ReserveRealmReceipt(t.Context(), "reply", value.Hash([]byte("reply")), 3)
	testcheck.NoError(t, err)
	testcheck.NoError(t, reservation.Record(t.Context(), []byte("yes")))
	if state, err := store.RegisterRealm(t.Context(), credential); state != framehost.Committed || err != nil {
		t.Fatalf("lost OpenRealm acknowledgement could not resume at capacity: %s, %v", state, err)
	}
	second := credential
	second.ID, second.OperationID = "other", "another"
	if state, err := store.RegisterRealm(t.Context(), second); state != framehost.NotCommitted || !errors.Is(err, frame.ErrCapacity) {
		t.Fatalf("new credential escaped the shared budget: %s, %v", state, err)
	}
	_, err = store.RealmOperation(t.Context(), second.OperationID)
	testcheck.ErrorIs(t, err, sql.ErrNoRows, "rejected credential was retained")
	testcheck.NoError(t, store.Close())
	config.Admission = framehost.NewAdmission()
	store, err = Open(t.Context(), config)
	testcheck.NoError(t, err)
	_, err = store.RealmReceipt(t.Context(), "reply")
	testcheck.ErrorIs(t, err, sql.ErrNoRows, "previous live authority retained a replay capability")
	restored, err := store.RealmCredential(t.Context(), credential.ID)
	if err != nil || restored != credential {
		t.Fatalf("epoch rotation lost original cleanup authentication: %+v, %v", restored, err)
	}
	_, err = store.ReserveRealmReceipt(t.Context(), "reply", value.Hash([]byte("reply")), 3)
	testcheck.ErrorIs(t, err, nil, "epoch rotation did not reclaim live-authority receipts")
	if state, err := store.RegisterRealm(t.Context(), second); state != framehost.NotCommitted || !errors.Is(err, frame.ErrCapacity) {
		t.Fatalf("old credentials stopped counting after rotation: %s, %v", state, err)
	}
}

func TestReopenRejectsAnInconsistentRealmHistoryCharge(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "history.db")
	config := Config{Path: path, Admission: framehost.NewAdmission()}
	store, err := Open(ctx, config)
	testcheck.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	reservation, err := store.ReserveRealmReceipt(ctx, "original", value.Hash([]byte("request")), 48)
	testcheck.NoError(t, err)
	testcheck.NoError(t, reservation.Record(ctx, []byte("recorded")))
	epoch := store.Epoch()
	_, err = store.db.ExecContext(ctx, `UPDATE frame_meta SET realm_history_bytes=realm_history_bytes-1 WHERE singleton=1`)
	testcheck.NoError(t, err)
	testcheck.NoError(t, store.Close())

	config.Admission = framehost.NewAdmission()
	reopened, err := Open(ctx, config)
	if reopened.Valid() {
		_ = reopened.Close()
	}
	testcheck.ErrorIs(t, err, errRealmHistoryIntegrity, "reopen trusted a false history charge")

	database, err := sql.Open("sqlite", path)
	testcheck.NoError(t, err)
	t.Cleanup(func() { _ = database.Close() })
	var persistedEpoch uint64
	testcheck.NoError(t, database.QueryRowContext(ctx, `SELECT epoch FROM frame_meta`).Scan(&persistedEpoch))
	testcheck.Equal(t, persistedEpoch, epoch, "rejected store advanced its epoch")
	var receipt []byte
	testcheck.NoError(t, database.QueryRowContext(ctx, `SELECT receipt FROM frame_realm_receipts WHERE operation_id=?`, "original").Scan(&receipt))
	testcheck.Equal(t, string(receipt), "recorded", "rejected store discarded the original receipt")
}

func TestRealmHistoryRejectsInvalidLimitsAndUnadmittedIdentities(t *testing.T) {
	path := filepath.Join(t.TempDir(), "history.db")
	_, err := Open(t.Context(), Config{Path: path, Admission: framehost.NewAdmission(), MaxRealmHistoryBytes: -1})
	testcheck.Error(t, err, "negative history budget was admitted")
	store, err := Open(t.Context(), Config{Path: path, Admission: framehost.NewAdmission(), MaxRealmHistoryBytes: 258})
	testcheck.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	for _, size := range []int64{0, -1} {
		if _, err := store.ReserveRealmReceipt(t.Context(), "invalid", value.Hash([]byte("invalid")), size); !errors.Is(err, frame.ErrInvalid) {
			t.Fatalf("invalid reservation %d: %v", size, err)
		}
	}
	_, err = store.ReserveRealmReceipt(t.Context(), "oversized", value.Hash([]byte("oversized")), 1<<63-1)
	testcheck.ErrorIs(t, err, frame.ErrCapacity, "reservation arithmetic overflowed")
	testcheck.ErrorIs(t, new(ReceiptReservation).Record(t.Context(), []byte("unadmitted")), frame.ErrInvalid, "unadmitted receipt was recorded")
}
