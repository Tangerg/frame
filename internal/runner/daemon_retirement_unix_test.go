//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

package runner

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"testing"
	"time"

	"github.com/Tangerg/frame/internal/operation"
	"github.com/Tangerg/frame/internal/testcheck"
)

const daemonRetirementFixture = "FRAME_DAEMON_RETIREMENT_FIXTURE"

func TestDaemonRetirementProcess(t *testing.T) {
	if os.Getenv(daemonRetirementFixture) != "1" {
		return
	}
	stopping := make(chan os.Signal, 1)
	signal.Notify(stopping, os.Interrupt)
	fmt.Fprintln(os.Stdout, "ready")
	<-stopping
	fmt.Fprintln(os.Stdout, "retained")
	<-stopping
	os.Exit(0)
}

func TestDaemonCloseCanAdvanceItsRetainedOriginalShutdown(t *testing.T) {
	command := exec.Command(os.Args[0], "-test.run=^TestDaemonRetirementProcess$")
	command.Env = append(os.Environ(), daemonRetirementFixture+"=1")
	reader, writer, err := os.Pipe()
	testcheck.NoError(t, err)
	t.Cleanup(func() { _ = reader.Close() })
	command.Stdout = writer
	directory, err := os.MkdirTemp("", "frame-close-")
	testcheck.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(directory) })
	original, err := NewDaemon(DaemonConfig{Executable: os.Args[0], Directory: directory, StartTimeout: time.Second})
	testcheck.NoError(t, err)
	process, err := startDaemonProcess(command)
	testcheck.NoError(t, err)
	testcheck.NoError(t, writer.Close())
	t.Cleanup(func() { _ = command.Process.Kill(); <-process.exited.Done() })
	original.startup = operation.NewCompletion[*daemonProcess]()
	original.startup.Complete(process, nil)
	lines := make(chan string, 2)
	go func() {
		defer close(lines)
		scanner := bufio.NewScanner(reader)
		for scanner.Scan() {
			lines <- scanner.Text()
		}
	}()
	wait, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	readLine := func(want string) {
		t.Helper()
		got := testcheck.Await(t, wait, lines, "lines")
		testcheck.Equal(t, got, want, "daemon state")
	}
	readLine("ready")
	abandoned, abandon := context.WithCancelCause(wait)
	cause := errors.New("caller stopped waiting for the retained shutdown")
	first := make(chan error, 1)
	go func() { first <- original.Close(abandoned) }()
	readLine("retained")
	abandon(cause)
	if err := <-first; !errors.Is(err, cause) || !errors.Is(err, context.Canceled) {
		t.Fatalf("initial shutdown wait: %v", err)
	}
	if process.exited.Completed() {
		t.Fatal("unconfirmed stop released the original owner")
	}
	testcheck.ErrorIs(t, original.Close(wait), nil, "a later close could not advance the original shutdown")
	for range 32 {
		testcheck.ErrorIs(t, original.Close(abandoned), nil, "confirmed exit changed on repeat close")
	}
}
