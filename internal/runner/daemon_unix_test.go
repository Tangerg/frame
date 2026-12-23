//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

package runner

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/Tangerg/frame/internal/testcheck"
)

func TestDaemonCloseDistinguishesItsStopFromAnOriginalCrash(t *testing.T) {
	for _, external := range []bool{false, true} {
		name := "requested stop"
		if external {
			name = "prior interrupt"
		}
		t.Run(name, func(t *testing.T) {
			directory, err := os.MkdirTemp("", "frame-daemon-")
			testcheck.NoError(t, err)
			t.Cleanup(func() { _ = os.RemoveAll(directory) })
			executable := filepath.Join(directory, "unready")
			testcheck.NoError(t, os.WriteFile(executable, []byte("#!/bin/sh\nexec /bin/sleep 60\n"), 0700))
			original, err := NewDaemon(DaemonConfig{Executable: executable, Directory: directory, StartTimeout: 100 * time.Millisecond})
			testcheck.NoError(t, err)
			t.Cleanup(func() {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				_ = original.Close(ctx)
			})
			_, err = original.Client().Identity(t.Context())
			testcheck.ErrorIs(t, err, context.DeadlineExceeded, "unready startup")
			cancelled, cancel := context.WithCancel(t.Context())
			cancel()
			for range 32 {
				testcheck.ErrorIs(t, original.ensureStarted(cancelled), context.DeadlineExceeded, "cancelled observer lost the startup outcome")
			}
			process, _ := original.startup.Wait(t.Context())
			if process == nil {
				t.Fatal("startup did not create the original process")
			}
			if external {
				testcheck.NoError(t, process.command.Process.Signal(os.Interrupt))
				<-process.exited.Done()
			}
			err = original.Close(t.Context())
			if external {
				if _, ok := errors.AsType[*exec.ExitError](err); !ok {
					t.Fatalf("original crash was hidden: %v", err)
				}
			} else if err != nil {
				t.Fatalf("requested stop did not confirm the original exit: %v", err)
			}
			for range 32 {
				testcheck.ErrorIs(t, original.Close(cancelled), err, "cancelled observer lost the shutdown outcome")
			}
		})
	}
}
