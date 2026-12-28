//go:build linux || darwin || freebsd || netbsd || openbsd || dragonfly

package localfile

import (
	"io"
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
	testcheck.NoError(t, syscall.Mkfifo(path, 0o600))
	for _, open := range []struct {
		name string
		call func() (io.Closer, error)
		want error
	}{
		{"file", func() (io.Closer, error) { file, _, err := OpenRegular(path); return file, err }, fs.ErrInvalid},
		{"root", func() (io.Closer, error) { return OpenRoot(path) }, syscall.ENOTDIR},
	} {
		t.Run(open.name, func(t *testing.T) {
			done := make(chan error, 1)
			go func() {
				opened, err := open.call()
				if err == nil {
					_ = opened.Close()
				}
				done <- err
			}()
			select {
			case err := <-done:
				testcheck.ErrorIs(t, err, open.want, "FIFO")
			case <-time.After(2 * time.Second):
				if writer, err := os.OpenFile(path, os.O_RDWR|syscall.O_NONBLOCK, 0); err == nil {
					writer.Close()
				}
				t.Fatal("open waited for a FIFO writer")
			}
		})
	}
}

func TestSyncDirectoryRefusesARegularFile(t *testing.T) {
	dir := t.TempDir()
	testcheck.NoError(t, os.WriteFile(filepath.Join(dir, "file"), nil, 0o600))
	root, err := OpenRoot(dir)
	testcheck.NoError(t, err)
	defer root.Close()
	testcheck.ErrorIs(t, SyncDirectory(root, "file"), fs.ErrInvalid, "a file cannot confirm directory durability")
}
