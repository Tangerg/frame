package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"

	"github.com/Tangerg/frame"
	framehost "github.com/Tangerg/frame/host"
	"github.com/Tangerg/frame/value"
)

func TestRefusedProtectionWritesDoNotFenceTheStore(t *testing.T) {
	store, _, a := testStore(t)
	ctx := t.Context()
	ref := framehost.UnitRef{InstallationID: "one", Release: value.Hash([]byte("release")), UnitID: "u"}
	binding := framehost.BindingSnapshot{Roots: []framehost.ExportRef{}, UnitRoots: []framehost.UnitRef{ref}, Units: []framehost.UnitBinding{{Source: ref, Configuration: value.Hash(nil)}}}
	orphan := framehost.UseApproval{ID: "orphan", ParentID: "missing", ExecutionID: "execution", Realm: "realm", Scope: "scope", ScopeGeneration: 1, Epoch: store.Epoch(), Binding: binding}
	err := a.Admit(ctx, func(ctx context.Context) error { _, err := store.ApproveUse(ctx, orphan); return err })
	if !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("use without its parent: %v", err)
	}
	unknown := framehost.ExitProof{AttemptID: "execution", Realm: "realm", ExitID: "exit", Kind: "test", Evidence: []byte("{}")}
	if err := store.SettleUse(ctx, "unknown", frame.ReleaseProof{CloseID: 1}); err != nil {
		t.Fatalf("completed Host close with no stored use: %v", err)
	}
	if err := store.ReleaseRealmUse(ctx, "unknown", "realm", "execution", unknown); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("release of an unknown use: %v", err)
	}
	if err := a.RecoveryError(); err != nil {
		t.Fatalf("a refused write fenced the store: %v", err)
	}
}

func TestRecoveredRealmUseRetainsItsFirstReleaseProof(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "store.db")
	store, err := Open(ctx, testConfig(path, framehost.NewAdmission()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	attempt := protectedAttempt(t, store)
	approval := protectedUse(t, store, attempt)
	proof := attempt.LocalExit("original-exit", "execution exited")
	release := func(p framehost.ExitProof) error {
		return store.ReleaseRealmUse(ctx, approval.ID, approval.Realm, attempt.ID, p)
	}
	if err := release(proof); !errors.Is(err, ErrConflict) {
		t.Fatalf("current Host approval was eligible for recovery: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err = Open(ctx, testConfig(path, framehost.NewAdmission()))
	if err != nil {
		t.Fatal(err)
	}
	if err := release(proof); err != nil {
		t.Fatal(err)
	}
	other := proof
	other.ExitID = "another-exit"
	if err := release(other); !errors.Is(err, ErrConflict) {
		t.Fatalf("another Realm proof replaced the original: %v", err)
	}
	if err := store.SettleUse(ctx, approval.ID, frame.ReleaseProof{CloseID: 1}); !errors.Is(err, ErrConflict) {
		t.Fatalf("a Host close replaced the Realm proof: %v", err)
	}
	if err := release(proof); err != nil {
		t.Fatalf("original Realm proof failed to replay: %v", err)
	}
}

func TestRealmUseReleaseRequiresProofOfTheOriginalExecution(t *testing.T) {
	store, _, _ := testStore(t)
	proof := framehost.ExitProof{AttemptID: "execution", Realm: "realm", ExitID: "exit", Kind: "test", Evidence: []byte("{}")}
	for name, mutate := range map[string]func(*framehost.ExitProof){
		"another execution": func(p *framehost.ExitProof) { p.AttemptID = "other" },
		"another realm":     func(p *framehost.ExitProof) { p.Realm = "other" },
		"missing kind":      func(p *framehost.ExitProof) { p.Kind = "" },
		"missing evidence":  func(p *framehost.ExitProof) { p.Evidence = nil },
	} {
		forged := proof
		mutate(&forged)
		if err := store.ReleaseRealmUse(t.Context(), "use", "realm", "execution", forged); !errors.Is(err, frame.ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
