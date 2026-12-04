package browser_test

import (
	"database/sql"
	"errors"
	"path/filepath"
	"testing"

	"github.com/Tangerg/frame/sdk/go"
	"github.com/Tangerg/frame/sdk/go/browser"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	"github.com/Tangerg/frame/sdk/go/sqlite"
)

func TestBridgeRequiresSQLiteHostAuthority(t *testing.T) {
	host, err := framehost.New(t.Context(), framehost.Config{})
	if err != nil {
		t.Fatal(err)
	}
	defer host.Close(t.Context())
	if _, err := browser.NewBridge(t.Context(), browser.BridgeConfig{Host: host, Source: testModules{}}); !errors.Is(err, frame.ErrInvalid) {
		t.Fatalf("volatile host opened a browser bridge: %v", err)
	}
}

func TestStoreHandleReplacementCannotRetargetTheHostAuthority(t *testing.T) {
	gate := framehost.NewAdmission()
	original, err := sqlite.Open(t.Context(), sqlite.Config{Path: filepath.Join(t.TempDir(), "original.db"), Admission: gate})
	if err != nil {
		t.Fatal(err)
	}
	copied := original
	defer copied.Close()
	replacement, err := sqlite.Open(t.Context(), sqlite.Config{Path: filepath.Join(t.TempDir(), "replacement.db"), Admission: gate})
	if err != nil {
		t.Fatal(err)
	}
	defer replacement.Close()
	host, err := framehost.New(t.Context(), framehost.Config{Authority: &original})
	if err != nil {
		t.Fatal(err)
	}
	defer host.Close(t.Context())
	original = replacement
	bridge, err := browser.NewBridge(t.Context(), browser.BridgeConfig{Host: host, Source: testModules{}})
	if err != nil {
		t.Fatal(err)
	}
	credentials, err := bridge.OpenRealm(t.Context(), "open-original", "0123456789abcdef0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	defer bridge.SealRealm(t.Context(), credentials.Token)
	if credential, err := copied.RealmOperation(t.Context(), "open-original"); err != nil || credential.ID != credentials.Realm.ID {
		t.Fatalf("original driver lost its database: %+v, %v", credential, err)
	}
	if _, err := replacement.RealmOperation(t.Context(), "open-original"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("original driver wrote to the replacement database: %v", err)
	}
}
