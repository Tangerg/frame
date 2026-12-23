package browser

import (
	"context"
	"path/filepath"
	"slices"
	"testing"
	"testing/synctest"

	"github.com/Tangerg/frame/internal/testcheck"
	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/runtime/sqlite"
	"github.com/Tangerg/frame/sdk/go"
	"github.com/Tangerg/frame/sdk/go/value"
)

func TestExecutionRetirementJoinsItsOriginalApproval(t *testing.T) {
	for _, stored := range []bool{false, true} {
		name := "rolled back"
		if stored {
			name = "committed acknowledgement lost"
		}
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				store, err := sqlite.Open(t.Context(), sqlite.Config{Path: filepath.Join(t.TempDir(), "state.sqlite"), Admission: framehost.NewAdmission()})
				testcheck.NoError(t, err)
				defer func() {
					testcheck.Check(t, store.Close())
				}()
				realm := framehost.RealmID("realm")
				source := frame.UnitRef{InstallationID: "original", Release: value.Hash(nil), UnitID: "view"}
				attempt := framehost.Attempt{
					ID: "execution", Epoch: store.Epoch(), Realm: string(realm), Profile: frame.BrowserJS,
					Scope: "scope", ScopeGeneration: 1, Generation: 1, Source: source,
					Units: []framehost.UnitBinding{{Source: source, Configuration: value.Hash(nil)}},
				}
				if stored {
					if state, err := store.RecordAttempt(t.Context(), attempt); state != framehost.Committed || err != nil {
						t.Fatalf("original approval: %s, %v", state, err)
					}
				}
				bridge := &Bridge{store: store, executionSlots: 1, sessions: newBoundedTable[framehost.RealmID, *realmSession]("realms", 1)}
				session := &realmSession{realm: realm, executions: make(map[string]*browserExecution), projectionBytes: 1}
				testcheck.NoError(t, bridge.sessions.reserve())
				bridge.sessions.commit(realm, session)
				entry := &browserExecution{
					session: session, attempt: attempt, projectionBytes: 1, approvalDone: make(chan struct{}),
					plan: LocalPlan{Realm: realm, Execution: Execution{ID: attempt.ID, Generation: "1"}},
				}
				lifetime := frame.NewLifetime(context.Background())
				resource, err := lifetime.Own(frame.Resource{Name: "original execution", Close: func(ctx context.Context) (frame.ReleaseState, error) { return bridge.closeExecution(ctx, entry) }})
				testcheck.NoError(t, err)
				entry.reserveExit(resource)
				session.executions[attempt.ID] = entry
				entries, current := bridge.reportedExecutions(session, ReconnectRequest{Authority: bridge.authority, Executions: []Execution{entry.plan.Execution}})
				if current || len(entries) != 0 {
					t.Fatal("pending approval authorized a reconnected execution")
				}
				closed := make(chan struct{})
				go func() {
					defer close(closed)
					if outcome, err := lifetime.Close(t.Context()); !outcome.Released || err != nil {
						t.Errorf("original execution did not retire: %+v, %v", outcome, err)
					}
				}()
				synctest.Wait()
				select {
				case <-closed:
					t.Fatal("retirement overtook the original approval")
				default:
				}
				bridge.mu.Lock()
				if session.executions[attempt.ID] != entry || !entry.isFenced() {
					t.Error("pending approval lost its original cleanup owner")
				}
				bridge.mu.Unlock()
				close(entry.approvalDone)
				<-closed
				if session.executions[attempt.ID] != nil || bridge.executionSlots != 0 || session.projectionBytes != 0 {
					t.Error("concluded original execution retained its registration")
				}
				observer, cancel := context.WithCancel(t.Context())
				cancel()
				for range 32 {
					state, err := bridge.closeExecution(observer, entry)
					if state != frame.ResourceReleased || err != nil {
						t.Fatalf("observer cancellation replaced confirmed release: %s, %v", state, err)
					}
				}
				records, err := store.Attempts(t.Context())
				testcheck.NoError(t, err)
				if stored {
					if len(records) != 1 || !isUnadmittedRecord(records[0]) {
						t.Fatalf("original non-admission proof did not settle: %+v", records)
					}
				} else if len(records) != 0 {
					t.Fatalf("rolled-back approval gained a replacement record: %+v", records)
				}
			})
		})
	}
}

func TestExitCoversExactlyTheUsesDelegatedThroughIt(t *testing.T) {
	parents := map[string]string{"parent": "", "child": "parent", "grandchild": "child", "sibling": "parent", "unrelated": ""}
	for root, covers := range map[string][]string{
		"parent": {"parent", "child", "grandchild", "sibling"},
		"child":  {"child", "grandchild"},
		"":       {"parent", "child", "grandchild", "sibling", "unrelated"},
	} {
		bridge := &Bridge{uses: map[string]*browserUse{"elsewhere": {grant: UseGrant{ID: "elsewhere", Execution: Execution{ID: "other"}}}}}
		for id, parent := range parents {
			bridge.uses[id] = &browserUse{grant: UseGrant{ID: id, ParentUseID: parent, Execution: Execution{ID: "execution"}}}
		}
		seen := map[string]bool{root: true, parents[root]: true}
		for _, use := range bridge.observeExitsLocked(root, "execution") {
			if !seen[use.grant.ParentUseID] {
				t.Errorf("exit of %q lists %s before its parent", root, use.grant.ID)
			}
			seen[use.grant.ID] = true
		}
		for id, use := range bridge.uses {
			if use.exitObserved != slices.Contains(covers, id) {
				t.Errorf("exit of %q observed at %s = %t", root, id, use.exitObserved)
			}
		}
	}
}

func TestControlIdentityFollowsThePublishedOperations(t *testing.T) {
	methods := slices.Clone(controlMethods)
	slices.Reverse(methods)
	if reordered, err := protocolIdentity(methods); err != nil || reordered != Protocol {
		t.Fatalf("dispatch order changed the protocol: %s", reordered)
	}
	for i, method := range methods {
		if method.name != readyMethod {
			continue
		}
		methods[i].effect = observes
		if changed, err := protocolIdentity(methods); err != nil || changed == Protocol {
			t.Fatal("changing retry semantics preserved the protocol")
		}
		methods[i] = method
		methods[i].input = payload[Execution]()
		if changed, err := protocolIdentity(methods); err != nil || changed == Protocol {
			t.Fatal("changing the Ready input preserved the protocol")
		}
		return
	}
	t.Fatal("missing Ready operation")
}

func FuzzRealmCredentialIdentity(f *testing.F) {
	for _, id := range []string{"realm", "realm:epoch", "realm.with.dots", "窗口.原始", ""} {
		f.Add(id)
	}
	key := realmSigner{1}
	f.Fuzz(func(t *testing.T, id string) {
		realm := framehost.RealmID(id)
		valid := realm.Validate() == nil
		decoded, admitted := key.authenticate(key.token(realm))
		if admitted != valid {
			t.Fatalf("credential admission changed the name contract: valid=%t, admitted=%t", valid, admitted)
		}
		if !admitted {
			return
		}
		testcheck.Equal(t, decoded, realm, "credential changed the original Realm")
	})
}
