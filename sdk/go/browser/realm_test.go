package browser_test

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go"
	"github.com/Tangerg/frame/sdk/go/browser"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	"github.com/Tangerg/frame/sdk/go/sqlite"
	"github.com/Tangerg/frame/sdk/go/value"
)

func TestResumedRealmPreservesItsExactBoundedIdentity(t *testing.T) {
	for _, test := range []struct {
		name  string
		realm browser.Realm
	}{
		{"punctuation in id", browser.Realm{ID: "realm.with.dots", Epoch: "epoch"}},
		{"punctuation in epoch", browser.Realm{ID: "realm", Epoch: "epoch.with.dots"}},
		{"bounded components", browser.Realm{ID: strings.Repeat("a", frame.MaxNameBytes), Epoch: strings.Repeat("b", frame.MaxNameBytes)}},
		{"unicode", browser.Realm{ID: "窗口.原始", Epoch: "纪元:一"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			e := openBridge(t, filepath.Join(t.TempDir(), "state.sqlite"), true)
			const resumeToken = "0123456789abcdef0123456789abcdef"
			_, err := e.store.RegisterRealm(e.ctx, sqlite.RealmCredential{ID: test.realm.ID, Epoch: test.realm.Epoch, OperationID: "original-realm", ResumeVerifier: value.Hash([]byte(resumeToken))})
			testcheck.NoError(t, err)
			credentials, err := e.bridge.ResumeRealm(e.ctx, test.realm, resumeToken)
			testcheck.NoError(t, err)
			projection, err := e.bridge.Poll(e.ctx, credentials.Token, browser.PollRequest{})
			if err != nil || projection.Realm != test.realm {
				t.Fatalf("resumed credential lost its Realm: %+v, %v", projection.Realm, err)
			}
			if err := test.realm.HostRealm().Validate(); err != nil {
				t.Fatalf("valid Realm components produced an invalid Frame identity: %v", err)
			}
		})
	}
}

func TestRealmComponentsCannotAliasAnotherRealmsExecutionProof(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "state.sqlite"), true)
	original := browser.Realm{ID: "realm:epoch", Epoch: "generation"}
	foreign := browser.Realm{ID: "realm", Epoch: "epoch:generation"}
	const resumeToken = "0123456789abcdef0123456789abcdef"
	_, err := e.store.RegisterRealm(e.ctx, sqlite.RealmCredential{ID: foreign.ID, Epoch: foreign.Epoch, OperationID: "foreign-realm", ResumeVerifier: value.Hash([]byte(resumeToken))})
	testcheck.NoError(t, err)
	credentials, err := e.bridge.ResumeRealm(e.ctx, foreign, resumeToken)
	testcheck.NoError(t, err)
	source := framehost.UnitRef{InstallationID: "provider", Release: value.Hash([]byte("provider")), UnitID: "view"}
	attempt := framehost.Attempt{
		ID: "original-execution", Epoch: e.store.Epoch(), Source: source,
		Units: []framehost.UnitBinding{{Source: source, Configuration: value.Hash(nil)}},
		Realm: string(original.HostRealm()), Profile: framehost.BrowserJS, Scope: "original-scope", ScopeGeneration: 1, Generation: 1,
	}
	_, err = e.store.RecordAttempt(e.ctx, attempt)
	testcheck.NoError(t, err)
	proof := browser.CloseProof{
		CloseID: "foreign-close", Authority: credentials.Authority, Realm: foreign,
		Execution: browser.Execution{ID: attempt.ID, Generation: "1"}, ScopeID: string(attempt.Scope), ScopeGeneration: "1",
		ScopeKind: browser.ExecutionScope, Instances: []string{attempt.ID}, Status: frame.ResourceReleased,
	}
	if ack, err := e.bridge.Prove(e.ctx, credentials.Token, proof); !errors.Is(err, framehost.ErrStaleBinding) || ack.Recorded {
		t.Fatalf("another Realm settled the original execution: %+v, %v", ack, err)
	}
	if record, err := e.store.Attempt(e.ctx, attempt.ID); err != nil || record.State() != framehost.AttemptApproved {
		t.Fatalf("foreign proof changed original protection: %+v, %v", record, err)
	}
	_, err = e.store.RegisterRealm(e.ctx, sqlite.RealmCredential{ID: original.ID, Epoch: original.Epoch, OperationID: "original-realm", ResumeVerifier: value.Hash([]byte(resumeToken))})
	testcheck.NoError(t, err)
	owner, err := e.bridge.ResumeRealm(e.ctx, original, resumeToken)
	testcheck.NoError(t, err)
	proof.Realm, proof.CloseID = original, "original-close"
	if ack, err := e.bridge.Prove(e.ctx, owner.Token, proof); err != nil || !ack.Recorded {
		t.Fatalf("original Realm cannot settle its execution: %+v, %v", ack, err)
	}
}

func TestResumeRealmPreservesCredentialReadFailures(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "state.sqlite"), false)
	t.Cleanup(func() { _ = e.store.Close() })
	credentials, err := e.bridge.OpenRealm(e.ctx, "realm", "0123456789abcdef0123456789abcdef")
	testcheck.NoError(t, err)
	for _, realm := range []browser.Realm{credentials.Realm, {ID: "missing", Epoch: "missing"}} {
		_, err := e.bridge.ResumeRealm(e.ctx, realm, "wrong-token")
		testcheck.ErrorIs(t, err, framehost.ErrFenced, "invalid credential classification")
	}
	canceled, cancel := context.WithCancel(e.ctx)
	cancel()
	if _, err := e.bridge.ResumeRealm(canceled, credentials.Realm, credentials.ResumeToken); !errors.Is(err, context.Canceled) || errors.Is(err, framehost.ErrFenced) {
		t.Fatalf("cancellation cause was lost: %v", err)
	}
	testcheck.NoError(t, e.store.Close())
	if _, err := e.bridge.ResumeRealm(e.ctx, credentials.Realm, credentials.ResumeToken); err == nil || errors.Is(err, framehost.ErrFenced) {
		t.Fatalf("storage failure was reported as a credential refusal: %v", err)
	}
}

func TestReconnectTransientFailurePreservesRealm(t *testing.T) {
	for _, mode := range []string{"canceled", "recovery"} {
		t.Run(mode, func(t *testing.T) {
			e := openBridge(t, filepath.Join(t.TempDir(), "reconnect.db"), true)
			plan := e.start("component")
			request := browser.ReconnectRequest{Authority: plan.Authority, Realm: plan.Realm, Executions: []browser.Execution{plan.Execution}}
			if result, err := e.bridge.Reconnect(e.ctx, e.credentials.Token, request); err != nil || result.Mode != browser.Revalidated {
				t.Fatalf("positive control: %+v %v", result, err)
			}
			ctx := e.ctx
			var expected error
			switch mode {
			case "canceled":
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(e.ctx)
				cancel()
				expected = context.Canceled
			case "recovery":
				expected = framehost.ErrRecoveryRequired
				e.host.Admission().RequireRecovery(framehost.ErrFenced)
			}
			result, err := e.bridge.Reconnect(ctx, e.credentials.Token, request)
			if !errors.Is(err, expected) || result.Mode == browser.CleanupOnly {
				t.Fatalf("unavailable validation changed realm authority: %+v, %v", result, err)
			}
			if mode == "recovery" {
				testcheck.NoError(t, e.host.Admission().Recover(e.ctx, func(context.Context) error { return nil }))
			}
			result, err = e.bridge.Reconnect(e.ctx, e.credentials.Token, request)
			_, snapshotErr := e.bridge.Snapshot(e.ctx, e.credentials.Token, browser.SnapshotRequest{OperationID: "after-transient", Points: []string{e.first.Ref().Name}})
			if err != nil || result.Mode != browser.Revalidated || snapshotErr != nil {
				t.Fatalf("transient %s validation permanently sealed original realm: retry=%+v err=%v snapshot=%v", mode, result, err, snapshotErr)
			}
			testcheck.NoError(t, e.bridge.CloseSnapshot(e.ctx, e.credentials.Token, "after-transient"))
		})
	}
}

func TestReconnectStaleAuthoritySealsRealm(t *testing.T) {
	e := openBridge(t, filepath.Join(t.TempDir(), "stale.db"), true)
	plan := e.start("component")
	authority := plan.Authority
	authority.Epoch = "previous-epoch"
	result, err := e.bridge.Reconnect(e.ctx, e.credentials.Token, browser.ReconnectRequest{Authority: authority, Realm: plan.Realm, Executions: []browser.Execution{plan.Execution}})
	if err != nil || result.Mode != browser.CleanupOnly {
		t.Fatalf("stale authority was not fenced: result=%+v err=%v", result, err)
	}
	_, err = e.bridge.Snapshot(e.ctx, e.credentials.Token, browser.SnapshotRequest{OperationID: "after-stale", Points: []string{e.first.Ref().Name}})
	testcheck.ErrorIs(t, err, framehost.ErrFenced, "stale authority kept the realm live")
}

func TestSharedStoreReservesSnapshotForItsOriginalRealm(t *testing.T) {
	e := openConfiguredBridge(t, filepath.Join(t.TempDir(), "receipt-identity.db"), true, func(config *browser.BridgeConfig) {
		config.MaxPending = 1
		config.Points = config.Points[:1]
	})
	other, err := browser.NewBridge(t.Context(), browser.BridgeConfig{Host: e.host, Source: testModules{}, Points: []framehost.ContractRef{e.first.Ref()}, MaxPending: 1})
	testcheck.NoError(t, err)
	bridges := []*browser.Bridge{e.bridge, other}
	credentials := make([]browser.Credentials, len(bridges))
	for i, bridge := range bridges {
		credentials[i], err = bridge.OpenRealm(e.ctx, fmt.Sprintf("open-realm-%d", i), "0123456789abcdef0123456789abcdef")
		testcheck.NoError(t, err)
		t.Cleanup(func() { testcheck.Check(t, bridge.SealRealm(e.ctx, credentials[i].Token)) })
	}
	type result struct {
		bridge   int
		snapshot browser.Snapshot
		err      error
	}
	for iteration := range 8 {
		request := browser.SnapshotRequest{OperationID: fmt.Sprintf("shared-capture-%d", iteration), Points: []string{e.first.Ref().Name}}
		start := make(chan struct{})
		completed := make(chan result, len(bridges))
		for i, bridge := range bridges {
			go func() {
				<-start
				snapshot, err := bridge.Snapshot(e.ctx, credentials[i].Token, request)
				completed <- result{bridge: i, snapshot: snapshot, err: err}
			}()
		}
		close(start)
		var accepted []result
		for range bridges {
			select {
			case outcome := <-completed:
				if outcome.err == nil {
					accepted = append(accepted, outcome)
					continue
				}
				if errors.Is(outcome.err, sqlite.ErrIndeterminate) || !errors.Is(outcome.err, sqlite.ErrConflict) && !errors.Is(outcome.err, framehost.ErrFenced) {
					t.Fatalf("another Realm was not refused before capture: %v", outcome.err)
				}
			case <-e.ctx.Done():
				t.Fatal(e.ctx.Err())
			}
		}
		if len(accepted) != 1 || accepted[0].snapshot.ID != request.OperationID {
			t.Fatalf("one operation acquired %d snapshot owners: %+v", len(accepted), accepted)
		}
		winner := accepted[0]
		if err := bridges[winner.bridge].CloseSnapshot(e.ctx, credentials[winner.bridge].Token, winner.snapshot.ID); err != nil {
			t.Fatalf("original snapshot could not close: %v", err)
		}
		for i, bridge := range bridges {
			fresh := snapshotRequest(e.first.Ref().Name)
			snapshot, err := bridge.Snapshot(e.ctx, credentials[i].Token, fresh)
			if err != nil || snapshot.ID != fresh.OperationID {
				t.Fatalf("bridge %d retained a stranded operation or lease: %+v, %v", i, snapshot, err)
			}
			testcheck.NoError(t, bridge.CloseSnapshot(e.ctx, credentials[i].Token, snapshot.ID))
		}
	}
}
