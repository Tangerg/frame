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
	t.Parallel()
	directory := filepath.Join(t.TempDir(), strings.Repeat("x", socketPathLimit()))
	socket := filepath.Join(directory, "control.sock")
	_, err := NewDaemon(DaemonConfig{Executable: "/unstarted-runner", Directory: directory, StartTimeout: time.Second})
	testcheck.ErrorIs(t, err, frame.ErrInvalid, "long daemon address")
	server, err := Open(Config{Directory: t.TempDir()})
	testcheck.NoError(t, err)
	t.Cleanup(func() { _ = server.Close() })
	_, err = server.Listen(socket)
	testcheck.ErrorIs(t, err, frame.ErrInvalid, "long listener address")
	if _, err := NewClient(socket); !errors.Is(err, frame.ErrInvalid) || errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unusable address was treated as absent authority: %v", err)
	}
	_, err = os.Stat(directory)
	testcheck.ErrorIs(t, err, os.ErrNotExist, "validation created state")
}

func TestSocketParentUsesTheOriginalPhysicalDirectory(t *testing.T) {
	t.Parallel()
	directory, err := os.MkdirTemp("", "frame-alias-")
	testcheck.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(directory) })
	owned := filepath.Join(directory, "owned")
	server, err := Open(Config{Directory: owned})
	testcheck.NoError(t, err)
	t.Cleanup(func() { testcheck.Check(t, server.Close()) })
	alias := filepath.Join(directory, "alias")
	testcheck.NoError(t, os.Symlink(owned, alias))
	listener, err := server.Listen(filepath.Join(alias, "socket"))
	testcheck.ErrorIs(t, err, nil, "physical directory alias was refused")
	testcheck.NoError(t, listener.Close())
	if listener, err := server.Listen(filepath.Join(directory, "foreign.sock")); err == nil {
		_ = listener.Close()
		t.Fatal("socket escaped its original directory")
	}
}

func TestRunnerRejectsAuthorityDirectoryWithForeignWriters(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	testcheck.NoError(t, os.Chmod(dir, 0777))
	if s, err := Open(Config{Directory: dir}); err == nil {
		_ = s.Close()
		t.Fatal("accepted shared state directory")
	}
	_, err := os.Stat(filepath.Join(dir, journalFilename))
	testcheck.ErrorIs(t, err, os.ErrNotExist, "untrusted directory used")
}
