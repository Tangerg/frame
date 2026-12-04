package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"

	"github.com/Tangerg/frame/internal/testcheck"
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
	testcheck.ErrorIs(t, err, sql.ErrNoRows, "use without its parent")
	anonymous := orphan
	anonymous.ParentID, anonymous.ExecutionID = "", ""
	err = a.Admit(ctx, func(ctx context.Context) error { _, err := store.ApproveUse(ctx, anonymous); return err })
	testcheck.ErrorIs(t, err, frame.ErrInvalid, "approval without an execution")
	unknown := framehost.ExitProof{AttemptID: "execution", Realm: "realm", ExitID: "exit", Kind: "test", Evidence: []byte("{}")}
	if err := store.SettleUse(ctx, orphan, frame.ReleaseProof{CloseID: 1}); err != nil {
		t.Fatalf("completed Host close with no stored use: %v", err)
	}
	testcheck.ErrorIs(t, store.ReleaseRealmUse(ctx, "unknown", unknown), sql.ErrNoRows, "release of an unknown use")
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
	testcheck.NoError(t, err)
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
	testcheck.ErrorIs(t, release(proof), ErrConflict, "current Host approval was eligible for recovery")
	otherScope := approval
	otherScope.ScopeGeneration++
	testcheck.ErrorIs(t, store.SettleUse(ctx, otherScope, frame.ReleaseProof{CloseID: 1}), ErrConflict, "local close matched another approval with the same ID")
	testcheck.NoError(t, store.Close())
	store, err = Open(ctx, testConfig(path, framehost.NewAdmission()))
	testcheck.NoError(t, err)
	testcheck.ErrorIs(t, store.SettleUse(ctx, approval, frame.ReleaseProof{CloseID: 1}), framehost.ErrFenced, "new Host accepted a local close for an earlier epoch")
	current := approval
	current.Epoch = store.Epoch()
	testcheck.ErrorIs(t, store.SettleUse(ctx, current, frame.ReleaseProof{CloseID: 1}), ErrConflict, "changing the request epoch released the original approval")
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
	testcheck.NoError(t, release(proof))
	other := proof
	other.ExitID = "another-exit"
	testcheck.ErrorIs(t, release(other), ErrConflict, "another Realm proof replaced the original")
	testcheck.ErrorIs(t, store.SettleUse(ctx, current, frame.ReleaseProof{CloseID: 1}), ErrConflict, "a Host close replaced the Realm proof")
	if err := release(proof); err != nil {
		t.Fatalf("original Realm proof failed to replay: %v", err)
	}
}
