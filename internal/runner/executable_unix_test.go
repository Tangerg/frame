//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

package runner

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

func TestFIFOIsRejectedBeforeReading(t *testing.T) {
	s, c, ctx := serveFixture(t)
	testcheck.NoError(t, c.Fence(ctx, 1))
	r := launchFixture(t, c, "fifo", 1, t.TempDir())
	r.Command = filepath.Join(r.Directory, "pipe")
	testcheck.NoError(t, syscall.Mkfifo(r.Command, 0o600))
	o, err := c.Launch(ctx, r)
	if err == nil || o.State != NotCreated {
		t.Fatalf("fifo: %+v %v", o, err)
	}
	_, err = s.Identity(ctx)
	testcheck.NoError(t, err)
}

func TestRecordAdmissionDoesNotWaitForAWriter(t *testing.T) {
	for _, name := range []string{journalFilename, receiptPath("receipt")} {
		t.Run(name, func(t *testing.T) {
			config := Config{Directory: t.TempDir()}
			path := filepath.Join(config.Directory, name)
			testcheck.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
			testcheck.NoError(t, syscall.Mkfifo(path, 0o600))
			done := make(chan error, 1)
			go func() {
				server, err := Open(config)
				if err == nil {
					_, _, err = server.readReceipt("receipt")
					err = errors.Join(err, server.Close())
				}
				done <- err
			}()
			select {
			case err := <-done:
				testcheck.ErrorIs(t, err, fs.ErrInvalid, "nonregular runner record")
			case <-time.After(2 * time.Second):
				writer, err := os.OpenFile(path, os.O_WRONLY|syscall.O_NONBLOCK, 0)
				testcheck.NoError(t, err)
				testcheck.NoError(t, writer.Close())
				t.Fatalf("reading the record waited for a FIFO writer: %v", <-done)
			}
		})
	}
}
