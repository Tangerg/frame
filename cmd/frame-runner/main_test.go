package main

import (
	"bufio"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Tangerg/frame/internal/runner"
	"github.com/Tangerg/frame/internal/testcheck"
	"github.com/Tangerg/frame/sdk/go/value"
)

type shutdownDiagnostic struct{ observed chan string }

func (d shutdownDiagnostic) Write(data []byte) (int, error) {
	d.observed <- string(data)
	return len(data), nil
}

func TestShutdownRetainsOriginalAuthorityWithoutControlTransport(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	directory := t.TempDir()
	server, err := runner.Open(runner.Config{Directory: directory})
	testcheck.NoError(t, err)
	testcheck.NoError(t, server.Fence(ctx, 1))
	identity, err := server.Identity(ctx)
	testcheck.NoError(t, err)
	program, err := os.ReadFile("/bin/sleep")
	testcheck.NoError(t, err)
	ref := runner.AttemptRef{AttemptID: "original-child", Epoch: 1, RunnerID: identity.ID}
	if _, err := server.Launch(ctx, runner.LaunchRequest{AttemptRef: ref, Command: "/bin/sleep", ExecutableDigest: value.Hash(program), Args: []string{"20"}, Configuration: value.Hash([]byte("shutdown"))}); err != nil {
		t.Fatal(err)
	}
	journal, saved := filepath.Join(directory, "attempts.json"), filepath.Join(directory, "saved-attempts.json")
	testcheck.NoError(t, os.Rename(journal, saved))
	testcheck.NoError(t, os.Mkdir(journal, 0700))
	restore := sync.OnceFunc(func() {
		if err := os.Remove(journal); err != nil {
			t.Error(err)
		}
		if err := os.Rename(saved, journal); err != nil {
			t.Error(err)
		}
	})
	signals := make(chan os.Signal, 1)
	diagnostic := shutdownDiagnostic{observed: make(chan string, 1)}
	done := make(chan struct{})
	var closeErr error
	go func() { closeErr = shutdown(server, signals, diagnostic); close(done) }()
	t.Cleanup(func() {
		restore()
		select {
		case <-done:
			return
		case signals <- os.Interrupt:
		}
		<-done
	})
	select {
	case line := <-diagnostic.observed:
		if !strings.Contains(line, "shutdown remains unconfirmed") {
			t.Fatal(line)
		}
	case <-done:
		t.Fatalf("shutdown discarded retained authority: %v", closeErr)
	case <-ctx.Done():
		t.Fatal(context.Cause(ctx))
	}
	if replacement, err := runner.Open(runner.Config{Directory: directory}); err == nil {
		_ = replacement.Close()
		t.Fatal("unconfirmed shutdown handed off directory authority")
	}
	restore()
	signals <- os.Interrupt
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal(context.Cause(ctx))
	}
	testcheck.NoError(t, closeErr)
	reopened, err := runner.Open(runner.Config{Directory: directory})
	testcheck.NoError(t, err)
	defer reopened.Close()
	observed, err := reopened.Inspect(ctx, ref)
	if err != nil || observed.State != runner.Exited || observed.ProofID == "" || observed.RunnerID != identity.ID {
		t.Fatalf("original proof lost: %+v %v", observed, err)
	}
}

func TestExecutableRetainsOriginalWaitAuthorityUntilJournalRecovers(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	executable := filepath.Join(t.TempDir(), "frame-runner")
	build := exec.CommandContext(ctx, "go", "build", "-o", executable, ".")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build executable: %v\n%s", err, output)
	}
	directory, err := os.MkdirTemp("", "frame-shutdown-")
	testcheck.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(directory) })
	socket := filepath.Join(directory, "socket")
	command := exec.Command(executable, "--"+runner.DirectoryFlag, directory, "--"+runner.SocketFlag, socket)
	stderr, err := command.StderrPipe()
	testcheck.NoError(t, err)
	testcheck.NoError(t, command.Start())
	diagnostics := make(chan string, 2)
	exited := make(chan struct{})
	var exitErr error
	go func() {
		scanner := bufio.NewScanner(stderr)
		for scanner.Scan() {
			select {
			case diagnostics <- scanner.Text():
			case <-ctx.Done():
			}
		}
		exitErr = errors.Join(scanner.Err(), command.Wait())
		close(exited)
	}()
	t.Cleanup(func() { _ = command.Process.Kill(); <-exited })
	client, err := runner.NewClient(socket)
	testcheck.NoError(t, err)
	var identity runner.Identity
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		identity, err = client.Identity(ctx)
		if err == nil {
			break
		}
		select {
		case <-exited:
			t.Fatalf("executable exited before readiness: %v", exitErr)
		case <-ctx.Done():
			t.Fatal(context.Cause(ctx))
		case <-ticker.C:
		}
	}
	testcheck.NoError(t, client.Fence(ctx, 1))
	program, err := os.ReadFile("/bin/sleep")
	testcheck.NoError(t, err)
	ref := runner.AttemptRef{AttemptID: "original-child", Epoch: 1, RunnerID: identity.ID}
	request := runner.LaunchRequest{AttemptRef: ref, Command: "/bin/sleep", ExecutableDigest: value.Hash(program), Args: []string{"20"}, Configuration: value.Hash([]byte("shutdown"))}
	if observed, err := client.Launch(ctx, request); err != nil || observed.State != runner.Running {
		t.Fatalf("launch original child: %+v %v", observed, err)
	}
	journal := filepath.Join(directory, "attempts.json")
	saved := filepath.Join(directory, "saved-attempts.json")
	testcheck.NoError(t, os.Rename(journal, saved))
	testcheck.NoError(t, os.Mkdir(journal, 0700))
	testcheck.NoError(t, command.Process.Signal(os.Interrupt))
	select {
	case line := <-diagnostics:
		if !strings.Contains(line, "shutdown remains unconfirmed") {
			t.Fatalf("missing unfinished-shutdown diagnostic: %q", line)
		}
	case <-exited:
		t.Fatalf("unconfirmed shutdown destroyed its original owner: %v", exitErr)
	case <-ctx.Done():
		t.Fatal(context.Cause(ctx))
	}
	select {
	case <-exited:
		t.Fatalf("unconfirmed shutdown destroyed its original owner: %v", exitErr)
	default:
	}
	if replacement, err := runner.Open(runner.Config{Directory: directory}); err == nil {
		_ = replacement.Close()
		t.Fatal("unconfirmed shutdown released directory authority")
	}
	testcheck.NoError(t, os.Remove(journal))
	testcheck.NoError(t, os.Rename(saved, journal))
	testcheck.NoError(t, command.Process.Signal(os.Interrupt))
	select {
	case <-exited:
		if exitErr != nil {
			t.Fatalf("confirmed shutdown failed: %v", exitErr)
		}
	case <-ctx.Done():
		t.Fatal("restored journal did not complete original shutdown")
	}
	reopened, err := runner.Open(runner.Config{Directory: directory})
	testcheck.NoError(t, err)
	defer reopened.Close()
	observed, err := reopened.Inspect(ctx, ref)
	if err != nil || observed.State != runner.Exited || observed.ProofID == "" || observed.RunnerID != identity.ID {
		t.Fatalf("original Wait proof did not survive shutdown: %+v %v", observed, err)
	}
	if _, err := os.Stat(saved); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("recovery left a second journal: %v", err)
	}
}
