//go:build linux || darwin || freebsd || netbsd || openbsd || dragonfly

package native

import (
	"context"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/Tangerg/frame/internal/testcheck"
)

func TestSourceRejectsFIFOWithoutWaitingForWriter(t *testing.T) {
	for _, source := range []string{"directory", "template"} {
		t.Run(source, func(t *testing.T) {
			ctx := authorContext(t)
			config, output, _ := authorFiles(t)
			pipe := filepath.Join(config.SourceDirectory, "source.fifo")
			testcheck.NoError(t, syscall.Mkfifo(pipe, 0600))
			var want error = syscall.ENOTDIR
			if source == "directory" {
				config.SourceDirectory = pipe
			} else {
				config.Template.Path = filepath.Base(pipe)
				want = fs.ErrInvalid
			}
			result := make(chan error, 1)
			go func() {
				workbench, err := Open(ctx, config, output)
				if err == nil {
					_ = workbench.Close(ctx)
				}
				result <- err
			}()
			select {
			case err := <-result:
				testcheck.ErrorIs(t, err, want, "file setup accepted a FIFO")
			case <-ctx.Done():
				// Release a blocked open before test cleanup.
				if fd, err := syscall.Open(pipe, syscall.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
					_ = syscall.Close(fd)
				}
				t.Fatal("source open waited for a FIFO writer")
			}
		})
	}
}

func TestUnlinkedViewCannotRemoveItsNamesSuccessor(t *testing.T) {
	workbench, _, _, reference, ctx := authorWorkbench(t)
	prepared, err := workbench.Prepare(ctx)
	testcheck.NoError(t, err)
	view, err := prepared.Acquire(ctx, authorOwner(t), reference)
	testcheck.NoError(t, err)
	path := view.file.Name()
	_, err = os.Lstat(path)
	testcheck.ErrorIs(t, err, os.ErrNotExist, "the view was published at a mutable path")
	testcheck.NoError(t, os.WriteFile(path, []byte("successor"), 0600))
	testcheck.NoError(t, view.WithReader(ctx, func(_ context.Context, reader io.Reader) error {
		content, err := io.ReadAll(reader)
		if err == nil && string(content) != expectedArticle {
			t.Fatalf("view followed a replacement: %q", content)
		}
		return err
	}))
	testcheck.NoError(t, view.Close(ctx))
	content, err := os.ReadFile(path)
	testcheck.NoError(t, err)
	testcheck.Equal(t, string(content), "successor", "view release modified a different file")
}
