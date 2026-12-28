package sqlite

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Tangerg/frame/internal/testcheck"
	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

func TestReopenedCatalogRequiresRestorationBeforeInstalling(t *testing.T) {
	ctx := t.Context()
	config := Config{Path: filepath.Join(t.TempDir(), "installations.db"), Admission: framehost.NewAdmission()}
	store, err := Open(ctx, config)
	testcheck.NoError(t, err)
	t.Cleanup(func() { testcheck.Check(t, store.Close()) })
	plugin, err := frame.Define(frame.Definition{Revision: framevalue.Hash(nil)})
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
	testcheck.NoError(t, host.Restore(ctx, []*frame.Plugin{plugin}))
	restored, ok := host.Installation(first.ID)
	if !ok || !restored.Enabled || restored.Release != first.Release {
		t.Fatalf("original installation missing after restoration: %+v", restored)
	}
	testcheck.NoError(t, config.Admission.Recover(ctx, func(context.Context) error { return nil }))
	_, err = host.Install(ctx, second)
	testcheck.NoError(t, err)
}

func TestReopenedStoreNamesEverythingThatNeedsRecovery(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "store.db")
	store, err := Open(ctx, testConfig(path, framehost.NewAdmission()))
	testcheck.NoError(t, err)
	t.Cleanup(func() { testcheck.Check(t, store.Close()) })
	plugin, err := frame.Define(frame.Definition{Revision: framevalue.Hash(nil)})
	testcheck.NoError(t, err)
	host, err := framehost.New(ctx, framehost.Config{Authority: store})
	testcheck.NoError(t, err)
	_, err = host.Install(ctx, framehost.InstallationConfig{ID: "installed", Plugin: plugin})
	testcheck.NoError(t, err)
	protectedAttempt(t, store)
	owner, err := store.Owner("documents")
	testcheck.NoError(t, err)
	_, err = owner.Prepare(ctx, []byte("request"))
	testcheck.NoError(t, err)
	testcheck.NoError(t, store.Close())
	admission := framehost.NewAdmission()
	reopened, err := Open(ctx, testConfig(path, admission))
	testcheck.NoError(t, err)
	t.Cleanup(func() { testcheck.Check(t, reopened.Close()) })
	cause := admission.RecoveryError()
	testcheck.ErrorIs(t, cause, framehost.ErrRecoveryRequired, "the reopened store")
	if errors.Is(cause, ErrIndeterminate) {
		t.Errorf("a reopened store reports a commit with an unknown result: %v", cause)
	}
	for _, reason := range []string{
		"an execution or a Use of an earlier Host still owes its exit",
		`the prepared submissions of the owner "documents" need Owner.RecoverPrepared`,
		"the stored installations need Host.Restore",
	} {
		if !strings.Contains(cause.Error(), reason) {
			t.Errorf("the recovery error does not say that %s: %v", reason, cause)
		}
	}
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
	plugin, err := frame.Define(frame.Definition{Revision: framevalue.Hash(nil)})
	testcheck.NoError(t, err)
	const id frame.InstallationID = "worker"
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
	original := framehost.InstallationRecord{ID: "worker", Release: framevalue.Hash([]byte("first")), Configuration: []byte{0, 0xff}, Enabled: true}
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
		func(record *framehost.InstallationRecord) { record.Release = framevalue.Hash(nil) },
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
	plugin, err := frame.Define(frame.Definition{Revision: framevalue.Hash(nil)})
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
	plugin, err := frame.Define(frame.Definition{Revision: framevalue.Hash(nil)})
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
	plugin, err := frame.Define(frame.Definition{Revision: framevalue.Hash(nil)})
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
	plugin, err := frame.Define(frame.Definition{Revision: framevalue.Hash([]byte("original-enable")), Units: []frame.Unit{{
		Declaration: frame.UnitDeclaration{ID: "main", Profile: frame.NativeGo},
		Setup: func(context.Context, frame.Setup) ([]frame.ExportValue, error) {
			setups.Add(1)
			return nil, nil
		},
	}}})
	testcheck.NoError(t, err)
	const installation frame.InstallationID = "original-enable"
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
		t.Fatalf("Enable() = %v, want an indeterminate commit that names %v", enableErr, ackLost)
	}
	records, err := store.Installations(t.Context())
	testcheck.NoError(t, err)
	if len(records) != 1 || !records[0].Enabled {
		t.Fatalf("enable did not actually commit: %+v", records)
	}
	testcheck.NoError(t, host.Restore(t.Context(), []*frame.Plugin{plugin}))
	testcheck.NoError(t, admission.Recover(t.Context(), func(context.Context) error { return nil }))
	plan, err := host.Plan(t.Context(), framehost.PlanRequest{UnitRoots: []frame.UnitRef{records[0].Unit("main")}})
	testcheck.NoError(t, err)
	_, err = host.Activate(t.Context(), plan)
	testcheck.NoError(t, err)
	testcheck.Equal(t, setups.Load(), 1, "original committed enable did not admit setup")
}

func TestStoreSchemaIdentityComparesInstalledLayoutAndOwnerGrants(t *testing.T) {
	path := filepath.Join(t.TempDir(), "owners.db")
	references := func(context.Context, Reader, frame.InstallationID) ([]framevalue.Digest, error) {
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
	withoutTables := OwnerSchema{ID: "tableless", References: references}
	a.Statements = []string{left, `INSERT INTO left_facts VALUES('original')`}
	b.Statements = []string{right}
	original, err := Open(t.Context(), Config{Path: path, Admission: framehost.NewAdmission(), Owners: []OwnerSchema{a, b, withoutTables}})
	testcheck.NoError(t, err)
	testcheck.NoError(t, original.Close())

	a.Statements = []string{formattedLeft, `INSERT INTO left_facts VALUES('new seed')`}
	reopened, err := Open(t.Context(), Config{Path: path, Admission: framehost.NewAdmission(), Owners: []OwnerSchema{withoutTables, b, a}})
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
		name    string
		owners  []OwnerSchema
		problem string
	}{
		{"changed literal", []OwnerSchema{changed, b, withoutTables}, "another schema"},
		{"reassigned tables", []OwnerSchema{swappedA, swappedB, withoutTables}, "had other tables"},
		{"missing owner", []OwnerSchema{a, b}, `it has the owner "tableless"`},
		{"additional owner", []OwnerSchema{a, b, withoutTables, {ID: "c", References: references}}, `it does not have the owner "c"`},
	} {
		t.Run(test.name, func(t *testing.T) {
			store, err := Open(t.Context(), Config{Path: path, Admission: framehost.NewAdmission(), Owners: test.owners})
			if err == nil {
				_ = store.Close()
				t.Fatal("incompatible schema was admitted")
			}
			if !errors.Is(err, errIncompatibleSchema) || !strings.Contains(err.Error(), test.problem) {
				t.Fatalf("Open returned %v; want an incompatible schema because %s", err, test.problem)
			}
		})
	}
}
