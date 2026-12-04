//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

package sqlite

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/Tangerg/frame/internal/testcheck"
	framehost "github.com/Tangerg/frame/sdk/go/host"
)

func TestDatabaseAuthoritiesInOneDirectoryRemainIndependent(t *testing.T) {
	directory := t.TempDir()
	first, err := Open(t.Context(), testConfig(filepath.Join(directory, "first.db"), framehost.NewAdmission()))
	testcheck.NoError(t, err)
	t.Cleanup(func() {
		if err := first.Close(); err != nil {
			t.Error(err)
		}
	})
	second, err := Open(t.Context(), testConfig(filepath.Join(directory, "second.db"), framehost.NewAdmission()))
	testcheck.NoError(t, err)
	t.Cleanup(func() {
		if err := second.Close(); err != nil {
			t.Error(err)
		}
	})
	if _, err := first.Installations(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := second.Installations(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestDatabaseAuthorityRejectsHardLinkAliases(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	testcheck.NoError(t, os.WriteFile(path, nil, 0600))
	alias := filepath.Join(filepath.Dir(path), "alias.db")
	testcheck.NoError(t, os.Link(path, alias))
	for _, name := range []string{path, alias} {
		if store, err := Open(t.Context(), testConfig(name, framehost.NewAdmission())); err == nil {
			_ = store.Close()
			t.Fatal("database authority accepted a hard-link alias")
		}
	}
}
