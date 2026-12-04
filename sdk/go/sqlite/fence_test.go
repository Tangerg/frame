package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"

	"github.com/Tangerg/frame/sdk/go"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	"github.com/Tangerg/frame/sdk/go/value"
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
	anonymous := orphan
	anonymous.ParentID, anonymous.ExecutionID = "", ""
	err = a.Admit(ctx, func(ctx context.Context) error { _, err := store.ApproveUse(ctx, anonymous); return err })
	if !errors.Is(err, frame.ErrInvalid) {
		t.Fatalf("approval without an execution: %v", err)
	}
	unknown := framehost.ExitProof{AttemptID: "execution", Realm: "realm", ExitID: "exit", Kind: "test", Evidence: []byte("{}")}
	if err := store.SettleUse(ctx, orphan, frame.ReleaseProof{CloseID: 1}); err != nil {
		t.Fatalf("completed Host close with no stored use: %v", err)
	}
	if err := store.ReleaseRealmUse(ctx, "unknown", unknown); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("release of an unknown use: %v", err)
	}
	if err := a.RecoveryError(); err != nil {
		t.Fatalf("a refused write fenced the store: %v", err)
	}
}

func TestChildApprovalCannotChangeItsParentsExecution(t *testing.T) {
	store, _, gate := testStore(t)
	parent := protectedUse(t, store, protectedAttempt(t, store))
	child := parent
	child.ID, child.ParentID = "child", parent.ID
	approve := func(request framehost.UseApproval) error {
		return gate.Admit(t.Context(), func(ctx context.Context) error {
			_, err := store.ApproveUse(ctx, request)
			return err
		})
	}
	for _, change := range []func(*framehost.UseApproval){
		func(a *framehost.UseApproval) { a.ExecutionID = "other" },
		func(a *framehost.UseApproval) { a.Realm = "other-realm" },
		func(a *framehost.UseApproval) { a.Scope = "other-scope" },
		func(a *framehost.UseApproval) { a.ScopeGeneration++ },
	} {
		foreign := child
		change(&foreign)
		if err := approve(foreign); !errors.Is(err, ErrConflict) {
			t.Fatalf("accepted a child outside its original delegation: %+v, %v", foreign, err)
		}
	}
	if err := approve(child); err != nil {
		t.Fatalf("original delegation was refused: %v", err)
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
		return store.ReleaseRealmUse(ctx, approval.ID, p)
	}
	if err := release(proof); !errors.Is(err, ErrConflict) {
		t.Fatalf("current Host approval was eligible for recovery: %v", err)
	}
	otherScope := approval
	otherScope.ScopeGeneration++
	if err := store.SettleUse(ctx, otherScope, frame.ReleaseProof{CloseID: 1}); !errors.Is(err, ErrConflict) {
		t.Fatalf("local close matched another approval with the same ID: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err = Open(ctx, testConfig(path, framehost.NewAdmission()))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SettleUse(ctx, approval, frame.ReleaseProof{CloseID: 1}); !errors.Is(err, framehost.ErrFenced) {
		t.Fatalf("new Host accepted a local close for an earlier epoch: %v", err)
	}
	current := approval
	current.Epoch = store.Epoch()
	if err := store.SettleUse(ctx, current, frame.ReleaseProof{CloseID: 1}); !errors.Is(err, ErrConflict) {
		t.Fatalf("changing the request epoch released the original approval: %v", err)
	}
	if record, err := store.Use(ctx, approval.ID); err != nil || record.Released() {
		t.Fatalf("original approval lost protection: %+v, %v", record, err)
	}
	for _, defect := range []struct {
		name   string
		mutate func(*framehost.ExitProof)
		want   error
	}{
		{"another execution", func(p *framehost.ExitProof) { p.AttemptID = "other" }, ErrConflict},
		{"another realm", func(p *framehost.ExitProof) { p.Realm = "other" }, ErrConflict},
		{"missing kind", func(p *framehost.ExitProof) { p.Kind = "" }, frame.ErrInvalid},
		{"missing evidence", func(p *framehost.ExitProof) { p.Evidence = nil }, frame.ErrInvalid},
	} {
		forged := proof
		defect.mutate(&forged)
		if err := release(forged); !errors.Is(err, defect.want) {
			t.Errorf("%s: %v", defect.name, err)
		}
	}
	if err := release(proof); err != nil {
		t.Fatal(err)
	}
	other := proof
	other.ExitID = "another-exit"
	if err := release(other); !errors.Is(err, ErrConflict) {
		t.Fatalf("another Realm proof replaced the original: %v", err)
	}
	if err := store.SettleUse(ctx, current, frame.ReleaseProof{CloseID: 1}); !errors.Is(err, ErrConflict) {
		t.Fatalf("a Host close replaced the Realm proof: %v", err)
	}
	if err := release(proof); err != nil {
		t.Fatalf("original Realm proof failed to replay: %v", err)
	}
}
