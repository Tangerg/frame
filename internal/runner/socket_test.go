//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

package runner

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go"
)

func TestInvalidSocketAddressNeverCreatesOrReconnectsAnAuthority(t *testing.T) {
	directory := filepath.Join(t.TempDir(), strings.Repeat("x", socketPathLimit()))
	socket := filepath.Join(directory, "control.sock")
	if _, err := NewDaemon(DaemonConfig{Executable: "/unstarted-runner", Directory: directory, StartTimeout: time.Second}); !errors.Is(err, frame.ErrInvalid) {
		t.Fatalf("long daemon address: %v", err)
	}
	server, err := Open(Config{Directory: t.TempDir()})
	testcheck.NoError(t, err)
	t.Cleanup(func() { _ = server.Close() })
	if _, err := server.Listen(socket); !errors.Is(err, frame.ErrInvalid) {
		t.Fatalf("long listener address: %v", err)
	}
	if _, err := NewClient(socket); !errors.Is(err, frame.ErrInvalid) || errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unusable address was treated as absent authority: %v", err)
	}
	if _, err := os.Stat(directory); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("validation created state: %v", err)
	}
}

func TestSocketParentUsesTheOriginalPhysicalDirectory(t *testing.T) {
	directory, err := os.MkdirTemp("", "frame-alias-")
	testcheck.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(directory) })
	owned := filepath.Join(directory, "owned")
	server, err := Open(Config{Directory: owned})
	testcheck.NoError(t, err)
	t.Cleanup(func() {
		if err := server.Close(); err != nil {
			t.Error(err)
		}
	})
	alias := filepath.Join(directory, "alias")
	testcheck.NoError(t, os.Symlink(owned, alias))
	listener, err := server.Listen(filepath.Join(alias, "socket"))
	if err != nil {
		t.Fatalf("physical directory alias was refused: %v", err)
	}
	testcheck.NoError(t, listener.Close())
	if listener, err := server.Listen(filepath.Join(directory, "foreign.sock")); err == nil {
		_ = listener.Close()
		t.Fatal("socket escaped its original directory")
	}
}

func TestRunnerRejectsAuthorityDirectoryWithForeignWriters(t *testing.T) {
	dir := t.TempDir()
	testcheck.NoError(t, os.Chmod(dir, 0777))
	if s, err := Open(Config{Directory: dir}); err == nil {
		_ = s.Close()
		t.Fatal("accepted shared state directory")
	}
	if _, err := os.Stat(filepath.Join(dir, journalFilename)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("untrusted directory used: %v", err)
	}
}
