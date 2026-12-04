package sqlite

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/Tangerg/frame/internal/testcheck"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	"golang.org/x/sys/windows"
)

func TestWindowsDatabaseAuthorityPinsItsLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "workspace state.db")
	open := func() (Store, error) {
		return Open(t.Context(), Config{Path: path, Admission: framehost.NewAdmission()})
	}
	store, err := open()
	testcheck.NoError(t, err)
	defer store.Close()
	if next, err := open(); !errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
		if next.Valid() {
			_ = next.Close()
		}
		t.Fatalf("original database lock admitted a competing authority: %v", err)
	}
	lock := path + authorityLockSuffix
	if err := os.Rename(lock, lock+".replaced"); err == nil {
		t.Fatal("windows replaced the original database lock")
	}
	epoch := store.Epoch()
	testcheck.NoError(t, store.Close())
	next, err := open()
	testcheck.NoError(t, err)
	defer next.Close()
	if next.Epoch() <= epoch {
		t.Fatal("reopen lost the original database state")
	}
}
