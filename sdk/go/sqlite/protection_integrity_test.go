package sqlite

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/Tangerg/frame/sdk/go"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	"github.com/Tangerg/frame/sdk/go/value"
)

func testAttempt(store Store) framehost.Attempt {
	source := framehost.UnitRef{InstallationID: "provider", Release: value.Hash(nil), UnitID: "main"}
	units := []framehost.UnitBinding{{Source: source, Configuration: value.Hash(nil)}}
	return framehost.Attempt{ID: "execution", Epoch: store.Epoch(), Source: source, Units: units, Realm: "realm", Profile: framehost.LocalProcess, Scope: "scope", ScopeGeneration: 1, Generation: 1}
}

func TestAttemptProtectionRequiresOneRealizableInstallationGraph(t *testing.T) {
	store, _, _ := testStore(t)
	attempt := testAttempt(store)
	consumer := attempt.Source
	provider := consumer
	provider.UnitID = "dependency"
	service, err := framehost.NewContract[string]("text", "1")
	if err != nil {
		t.Fatal(err)
	}
	attempt.Units[0].Imports = []framehost.ImportBinding{{Slot: "text", Contract: service.Ref(), Providers: []framehost.ExportRef{provider.Export("text", service.Ref())}}}
	attempt.Units = append(attempt.Units, framehost.UnitBinding{Source: provider, Configuration: value.Hash(nil)})
	attempt.Source = provider
	if state, err := store.RecordAttempt(t.Context(), attempt); state != framehost.NotCommitted || !errors.Is(err, frame.ErrInvalid) {
		t.Fatalf("a dependency claimed its consumer's protection: %s, %v", state, err)
	}
	attempt.Source = consumer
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
	if err := store.admission.Admit(t.Context(), func(ctx context.Context) error { _, err := store.ApproveUse(ctx, approval); return err }); err != nil {
		t.Fatal(err)
	}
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
				settle = func() error { return store.ReleaseAttempt(t.Context(), proof) }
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
				settle = func() error {
					return store.ReleaseRealmUse(t.Context(), id, proof)
				}
			}
			if _, err := store.db.ExecContext(t.Context(), corrupt, value.Hash([]byte("corrupted request")), id); err != nil {
				t.Fatal(err)
			}
			if err := settle(); err == nil {
				t.Error("corrupted original request was allowed to release execution protection")
			}
			if admission.RecoveryError() == nil {
				t.Error("storage integrity failure did not require recovery")
			}
			var protected bool
			if err := store.db.QueryRowContext(t.Context(), protectedQuery, id).Scan(&protected); err != nil {
				t.Fatal(err)
			}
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
			if _, err := store.db.ExecContext(t.Context(), corrupt, value.Hash([]byte("corrupted request")), id); err != nil {
				t.Fatal(err)
			}
			if err := approve(); err == nil {
				t.Error("corrupted original record admitted execution protection")
			}
			if admission.RecoveryError() == nil {
				t.Error("storage integrity failure did not require recovery")
			}
		})
	}
}

func TestStoredAttemptProofMustProveItsOriginalExit(t *testing.T) {
	for _, field := range []string{"exit identity", "kind", "evidence"} {
		t.Run(field, func(t *testing.T) {
			store, _, _ := testStore(t)
			attempt := protectedAttempt(t, store)
			proof := attempt.LocalExit("not-started", "original execution never started")
			switch field {
			case "exit identity":
				proof.ExitID = ""
			case "kind":
				proof.Kind = ""
			case "evidence":
				proof.Evidence = nil
			}
			encoded, err := json.Marshal(proof)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := store.db.ExecContext(t.Context(), `UPDATE frame_attempts SET proof=? WHERE id=?`, encoded, attempt.ID); err != nil {
				t.Fatal(err)
			}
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
			if err != nil {
				t.Fatal(err)
			}
			if _, err := store.db.ExecContext(t.Context(), `UPDATE frame_use_approvals SET proof=? WHERE id=?`, encoded, approval.ID); err != nil {
				t.Fatal(err)
			}
			if record, err := store.Use(t.Context(), approval.ID); err == nil {
				t.Errorf("foreign or missing execution proof restored: %+v", record)
			}
		})
	}
}

func TestAttemptWithoutProvenStateDoesNotClaimExit(t *testing.T) {
	if (framehost.AttemptRecord{}).ExitProven() {
		t.Fatal("zero-value attempt claimed that execution has exited")
	}
}

func TestStoredAttemptRequiresCompleteScope(t *testing.T) {
	store, _, _ := testStore(t)
	attempt := protectedAttempt(t, store)
	attempt.ScopeGeneration = 0
	encoded, err := json.Marshal(attempt)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(t.Context(), `UPDATE frame_attempts SET request=?,request_digest=? WHERE id=?`, encoded, value.Hash(encoded), attempt.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Attempt(t.Context(), attempt.ID); err == nil {
		t.Fatal("stored attempt accepted a scope without its generations")
	}
}
