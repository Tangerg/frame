package sqlite

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Tangerg/frame/internal/testcheck"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	"github.com/Tangerg/frame/sdk/go/value"
)

func TestInstallationConfirmationAdvancesOnlyItsOriginalReceipt(t *testing.T) {
	store, _, admission := testStore(t)
	ctx := t.Context()
	err := admission.Admit(ctx, func(admitted context.Context) error {
		for _, id := range []framehost.InstallationID{"first", "second"} {
			record := framehost.InstallationRecord{ID: id, Release: value.Hash([]byte(id))}
			state, err := store.CommitInstallation(admitted, framehost.InstallationChange{After: &record})
			if state != framehost.Committed || err != nil {
				t.Fatalf("stage installation %s: %s, %v", id, state, err)
			}
		}
		return store.ConfirmInstallation(admitted, "second")
	})
	testcheck.NoError(t, err)
	pending, err := store.control.Pending(ctx)
	if err != nil || len(pending) != 1 || pending[0].State != framehost.Committed || string(pending[0].Evidence) != "first" {
		t.Fatalf("confirmation affected unrelated evidence: %+v, %v", pending, err)
	}
}

func TestCanceledInstallationPreparationReleasesItsPrivateReceipt(t *testing.T) {
	admission := framehost.NewAdmission()
	config := testConfig(filepath.Join(t.TempDir(), "private-receipts.db"), admission)
	config.MaxSubmissionsPerOwner = 1
	projections := 0
	config.Owners[0].ProjectInstallation = func(context.Context, Executor, framehost.InstallationChange) error {
		projections++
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
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var canceled atomic.Bool
	installTransactionFault(t, store, transactionFault{afterExec: func(statement string) error {
		if statement == "COMMIT" && canceled.CompareAndSwap(false, true) {
			cancel()
		}
		return nil
	}})
	installation := framehost.InstallationConfig{ID: "example", Plugin: plugin}
	_, err = host.Install(ctx, installation)
	testcheck.ErrorIs(t, err, context.Canceled, "original cancellation was lost")
	if projections != 0 {
		t.Fatalf("canceled installation ran %d business projections", projections)
	}
	records, err := store.Installations(t.Context())
	if err != nil || len(records) != 0 {
		t.Fatalf("canceled installation retained facts: records=%v error=%v", records, err)
	}
	var receipts int
	if err := store.Read(t.Context(), func(reader Reader) error {
		return reader.QueryRowContext(t.Context(), `SELECT count(*) FROM frame_submissions WHERE owner_id=?`, store.control.id).Scan(&receipts)
	}); err != nil || receipts != 0 {
		t.Fatalf("canceled installation retained its private receipt: count=%d error=%v", receipts, err)
	}
	if admission.RecoveryError() != nil {
		t.Fatalf("known rejection fenced the Host: %v", admission.RecoveryError())
	}
	if _, err := host.Install(t.Context(), installation); err != nil {
		t.Fatalf("canceled installation occupied the private receipt budget: %v", err)
	}
	if projections != 1 {
		t.Fatalf("later installation ran %d business projections, want one", projections)
	}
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
	testcheck.NoError(t, host.Disable(t.Context(), installation))
	var commits atomic.Int64
	var lostAck, failedReconciliation atomic.Bool
	ackLost := errors.New("test: enable COMMIT acknowledgement was lost")
	readUnavailable := errors.New("test: original settlement temporarily unavailable")
	installTransactionFault(t, store, transactionFault{
		afterExec: func(statement string) error {
			if statement == "COMMIT" && commits.Add(1) == 2 {
				lostAck.Store(true)
				return ackLost
			}
			return nil
		},
		beforeExec: func(statement string) error {
			if statement == "BEGIN IMMEDIATE" && lostAck.Load() && failedReconciliation.CompareAndSwap(false, true) {
				return readUnavailable
			}
			return nil
		},
	})
	enableErr := host.Enable(t.Context(), installation)
	if framehost.InstallationConclusion(enableErr) != framehost.CommitIndeterminate {
		t.Fatalf("expected committed enable with unavailable acknowledgement: %v", enableErr)
	}
	records, err := store.RecoverInstallations(t.Context())
	testcheck.NoError(t, err)
	if len(records) != 1 || !records[0].Enabled {
		t.Fatalf("enable did not actually commit: %+v", records)
	}
	testcheck.NoError(t, host.Restore(t.Context(), []*framehost.Plugin{plugin}))
	testcheck.NoError(t, admission.Recover(t.Context(), func(context.Context) error { return nil }))
	retryErr := host.Enable(t.Context(), installation)
	_, activateErr := host.ActivateUnit(t.Context(), "", records[0].Unit("main"))
	restored, _ := host.Installation(installation)
	t.Logf("enable=%v; durable enabled=%t; restored enabled=%t; recovery=%v; retry enable=%v; activate=%v; setup calls=%d", enableErr, records[0].Enabled, restored.Enabled, admission.RecoveryError(), retryErr, activateErr, setups.Load())
	if activateErr != nil {
		t.Error("successful SQLite/Host recovery left the original committed enable permanently fenced")
	}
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
	if err != nil {
		t.Fatalf("layout or bootstrap source changed the schema identity: %v", err)
	}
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
