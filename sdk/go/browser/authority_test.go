package browser_test

import (
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go"
	"github.com/Tangerg/frame/sdk/go/browser"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	"github.com/Tangerg/frame/sdk/go/sqlite"
)

func TestBridgeRequiresSQLiteHostAuthority(t *testing.T) {
	host, err := framehost.New(t.Context(), framehost.Config{})
	testcheck.NoError(t, err)
	defer host.Close(t.Context())
	_, err = browser.NewBridge(t.Context(), browser.BridgeConfig{Host: host, Source: testModules{}})
	testcheck.ErrorIs(t, err, frame.ErrInvalid, "volatile host opened a browser bridge")
}

func TestStoreHandleReplacementCannotRetargetTheHostAuthority(t *testing.T) {
	gate := framehost.NewAdmission()
	original, err := sqlite.Open(t.Context(), sqlite.Config{Path: filepath.Join(t.TempDir(), "original.db"), Admission: gate})
	testcheck.NoError(t, err)
	copied := original
	defer copied.Close()
	replacement, err := sqlite.Open(t.Context(), sqlite.Config{Path: filepath.Join(t.TempDir(), "replacement.db"), Admission: gate})
	testcheck.NoError(t, err)
	defer replacement.Close()
	host, err := framehost.New(t.Context(), framehost.Config{Authority: &original})
	testcheck.NoError(t, err)
	defer host.Close(t.Context())
	original = replacement
	bridge, err := browser.NewBridge(t.Context(), browser.BridgeConfig{Host: host, Source: testModules{}})
	testcheck.NoError(t, err)
	credentials, err := bridge.OpenRealm(t.Context(), "open-original", "0123456789abcdef0123456789abcdef")
	testcheck.NoError(t, err)
	defer bridge.SealRealm(t.Context(), credentials.Token)
	if credential, err := copied.RealmOperation(t.Context(), "open-original"); err != nil || credential.ID != credentials.Realm.ID {
		t.Fatalf("original driver lost its database: %+v, %v", credential, err)
	}
	_, err = replacement.RealmOperation(t.Context(), "open-original")
	testcheck.ErrorIs(t, err, sql.ErrNoRows, "original driver wrote to the replacement database")
}
