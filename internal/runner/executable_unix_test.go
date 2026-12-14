//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

package runner

import (
	"path/filepath"
	"syscall"
	"testing"

	"github.com/Tangerg/frame/internal/testcheck"
)

func TestFIFOIsRejectedBeforeReading(t *testing.T) {
	t.Parallel()
	s, c, ctx := serveFixture(t)
	testcheck.NoError(t, c.Fence(ctx, 1))
	r := launchFixture(t, c, "fifo", 1, t.TempDir())
	r.Command = filepath.Join(r.Directory, "pipe")
	testcheck.NoError(t, syscall.Mkfifo(r.Command, 0600))
	o, err := c.Launch(ctx, r)
	if err == nil || o.State != NotCreated {
		t.Fatalf("fifo: %+v %v", o, err)
	}
	_, err = s.Identity(ctx)
	testcheck.NoError(t, err)
}
