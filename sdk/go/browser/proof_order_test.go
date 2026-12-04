package browser

import (
	"context"
	"path/filepath"
	"testing"

	framehost "github.com/Tangerg/frame/sdk/go/host"
	"github.com/Tangerg/frame/sdk/go/sqlite"
)

func TestUseProofFencesLiveDescendantsBeforeReadingProjection(t *testing.T) {
	ctx := context.Background()
	store, err := sqlite.Open(ctx, sqlite.Config{Path: filepath.Join(t.TempDir(), "state.sqlite"), Admission: framehost.NewAdmission()})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	realm := Realm{ID: "realm", Epoch: "1"}
	execution := Execution{ID: "execution", Generation: "1"}
	bridge := &Bridge{config: BridgeConfig{Store: store}, uses: map[string]*browserUse{
		"parent":     {grant: UseGrant{ID: "parent", Realm: realm, Execution: execution}},
		"child":      {grant: UseGrant{ID: "child", ParentUseID: "parent", Realm: realm, Execution: execution}},
		"grandchild": {grant: UseGrant{ID: "grandchild", ParentUseID: "child", Realm: realm, Execution: execution}},
		"unrelated":  {grant: UseGrant{ID: "unrelated", Realm: realm, Execution: execution}},
	}}
	proof := framehost.ExitProof{ExitID: "close"}
	if err := bridge.releaseUseTree(ctx, "parent", framehost.Attempt{ID: execution.ID, Realm: string(realm.HostRealm())}, proof); err == nil {
		t.Fatal("closed projection unexpectedly succeeded")
	}
	for _, id := range []string{"parent", "child", "grandchild"} {
		if !bridge.uses[id].exitObserved {
			t.Errorf("%s can admit descendants while the release projection is unavailable", id)
		}
	}
	if bridge.uses["unrelated"].exitObserved {
		t.Fatal("parent proof fenced an unrelated Use")
	}
}
