package sqlite

import (
	"context"
	"testing"

	"github.com/Tangerg/frame/internal/testcheck"
	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

func TestRealmProtectionReadsOnlyOpenApprovalsOfRegisteredRealms(t *testing.T) {
	store, _, admission := testStore(t)
	ctx := t.Context()
	for _, realm := range []framehost.RealmID{"destroyed", "resident"} {
		state, err := store.RegisterRealm(ctx, RealmCredential{ID: realm, OperationID: string(realm), ResumeVerifier: framevalue.Hash([]byte(realm))})
		testcheck.NoError(t, err)
		testcheck.Equal(t, state, framehost.Committed, "register Realm")
	}
	for _, test := range []struct {
		id    string
		realm string
	}{
		{"pending", "destroyed"},
		{"settled", "destroyed"},
		{"resident", "resident"},
		{"outside", "not-registered"},
	} {
		attempt := testAttempt(store)
		attempt.ID, attempt.Realm, attempt.Profile = test.id, test.realm, frame.BrowserJS
		state, err := store.RecordAttempt(ctx, attempt)
		testcheck.NoError(t, err)
		testcheck.Equal(t, state, framehost.Committed, "approve attempt")
		approval := framehost.UseApproval{ID: "use-" + attempt.ID, ExecutionID: attempt.ID, Realm: framehost.RealmID(attempt.Realm), Scope: attempt.Scope, ScopeGeneration: 1, Epoch: store.Epoch(), Binding: attempt.Binding()}
		testcheck.NoError(t, admission.Admit(ctx, func(ctx context.Context) error {
			_, err := store.ApproveUse(ctx, approval)
			return err
		}))
		if test.id == "settled" {
			testcheck.NoError(t, store.SettleUse(ctx, approval, frame.ReleaseProof{CloseID: 1}))
			testcheck.NoError(t, store.AcceptExit(ctx, attempt.LocalExit("finished", "original execution ended")))
		}
	}
	testcheck.NoError(t, store.MarkRealmDestroyed(ctx, "destroyed"))

	recovery, err := store.DestroyedRealmAttempts(ctx)
	testcheck.NoError(t, err)
	if len(recovery) != 1 || recovery[0].Attempt.ID != "pending" {
		t.Fatalf("unexpected destruction recovery: %+v", recovery)
	}
	protection, err := store.UnsettledRealmProtection(ctx)
	testcheck.NoError(t, err)
	if len(protection.Attempts) != 2 || protection.Attempts[0].ID != "pending" || protection.Attempts[1].ID != "resident" ||
		len(protection.Uses) != 2 || protection.Uses[0].ID != "use-pending" || protection.Uses[1].ID != "use-resident" {
		t.Fatalf("unexpected Realm protection: %+v", protection)
	}
	_, err = store.db.ExecContext(ctx, `UPDATE frame_attempts SET request_digest=? WHERE id='pending'`, framevalue.Hash([]byte("corrupt")))
	testcheck.NoError(t, err)
	_, err = store.DestroyedRealmAttempts(ctx)
	testcheck.Error(t, err, "destruction recovery used invalid approval")
	_, err = store.UnsettledRealmProtection(ctx)
	testcheck.Error(t, err, "Realm protection used invalid approval")
}
