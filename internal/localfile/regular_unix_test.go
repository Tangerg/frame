//go:build linux || darwin || freebsd || netbsd || openbsd || dragonfly

package localfile

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/Tangerg/frame/internal/testcheck"
)

func TestFIFORefusedWithoutWaitingForWriter(t *testing.T) {
	path := filepath.Join(t.TempDir(), "source")
	testcheck.NoError(t, syscall.Mkfifo(path, 0600))
	done := make(chan error, 1)
	go func() {
		file, _, err := OpenRegular(path)
		if file != nil {
			_ = file.Close()
		}
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, fs.ErrInvalid) {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		if writer, err := os.OpenFile(path, os.O_RDWR|syscall.O_NONBLOCK, 0); err == nil {
			writer.Close()
		}
		t.Fatal("open waited for a FIFO writer")
	}
}

func TestSyncDirectoryRefusesARegularFile(t *testing.T) {
	dir := t.TempDir()
	testcheck.NoError(t, os.WriteFile(filepath.Join(dir, "file"), nil, 0600))
	root, err := OpenRoot(dir)
	testcheck.NoError(t, err)
	defer root.Close()
	testcheck.ErrorIs(t, SyncDirectory(root, "file"), fs.ErrInvalid, "a file cannot confirm directory durability")
}
