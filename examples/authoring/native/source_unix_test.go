//go:build linux || darwin || freebsd || netbsd || openbsd || dragonfly

package native

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/Tangerg/frame/examples/document"
	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go/value"
)

func TestSourceRejectsFIFOWithoutWaitingForWriter(t *testing.T) {
	ctx := authorContext(t)
	directory := t.TempDir()
	path := filepath.Join(directory, "source.fifo")
	testcheck.NoError(t, syscall.Mkfifo(path, 0600))
	root, err := os.OpenRoot(directory)
	testcheck.NoError(t, err)
	defer root.Close()
	reader, err := document.NewFileReader(root, maxSourceBytes)
	testcheck.NoError(t, err)
	result := make(chan error, 1)
	go func() {
		_, err := reader.Read(ctx, document.DocumentRef{Path: "source.fifo", Revision: value.Hash(nil)})
		result <- err
	}()
	select {
	case err := <-result:
		if !errors.Is(err, fs.ErrInvalid) {
			t.Fatalf("FIFO was not refused as a nonregular source: %v", err)
		}
	case <-ctx.Done():
		// An old blocking reader must be released before test cleanup.
		if descriptor, err := syscall.Open(path, syscall.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
			_ = syscall.Close(descriptor)
		}
		t.Fatal("source open waited for a FIFO writer")
	}
}
