//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

package runner

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go"
)

func unreadyDaemon(t *testing.T) *Daemon {
	t.Helper()
	directory := listenerDirectory(t)
	executable := filepath.Join(directory, "unready")
	testcheck.NoError(t, os.WriteFile(executable, []byte("#!/bin/sh\nexec /bin/sleep 60\n"), 0o700))
	daemon, err := NewDaemon(DaemonConfig{Executable: executable, Directory: directory, StartTimeout: 100 * time.Millisecond})
	testcheck.NoError(t, err)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = daemon.Close(ctx)
	})
	return daemon
}

func TestAbandonedStartupStillStopsTheProcessThatItCreates(t *testing.T) {
	daemon := unreadyDaemon(t)
	abandoned, abandon := context.WithCancel(t.Context())
	abandon()
	testcheck.ErrorIs(t, daemon.ensureStarted(abandoned), context.Canceled, "abandoned startup")
	testcheck.ErrorIs(t, daemon.Close(abandoned), context.Canceled, "abandoned close")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	process, err := daemon.startup.Wait(ctx)
	testcheck.ErrorIs(t, err, context.DeadlineExceeded, "startup ended with its first caller")
	testcheck.Await(t, ctx, process.exited.Done(), "exit of the abandoned process")
}

func TestDaemonStartsNoRivalOfAnUnintelligibleListener(t *testing.T) {
	directory := listenerDirectory(t)
	listener, err := net.Listen("unix", filepath.Join(directory, controlSocketName))
	testcheck.NoError(t, err)
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		if connection, err := listener.Accept(); err == nil {
			_, _ = newControlConnection(connection).readLine()
			_, _ = io.WriteString(connection, "unintelligible\n")
			_ = connection.Close()
		}
	}()
	daemon, err := NewDaemon(DaemonConfig{Executable: filepath.Join(directory, "missing"), Directory: directory, StartTimeout: 5 * time.Second})
	testcheck.NoError(t, err)
	_, err = daemon.Client().Identity(t.Context())
	testcheck.ErrorIs(t, err, frame.ErrInvalid, "unintelligible listener")
}

func TestDaemonCloseDistinguishesItsStopFromAnOriginalCrash(t *testing.T) {
	for _, external := range []bool{false, true} {
		name := "requested stop"
		if external {
			name = "prior interrupt"
		}
		t.Run(name, func(t *testing.T) {
			original := unreadyDaemon(t)
			_, err := original.Client().Identity(t.Context())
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
