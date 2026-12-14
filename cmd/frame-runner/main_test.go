//go:build unix

package main

import (
	"context"
	"os"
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

func shutdownChild(t *testing.T, runnerID string) runner.LaunchRequest {
	t.Helper()
	const command = "/bin/cat"
	program, err := os.ReadFile(command)
	testcheck.NoError(t, err)
	// The runner owns the open stdin pipe, so only its shutdown advances this fixture to Wait.
	return runner.LaunchRequest{
		AttemptRef: runner.AttemptRef{AttemptID: "original-child", Epoch: 1, RunnerID: runnerID},
		Command:    command, ExecutableDigest: value.Hash(program), Configuration: value.Hash([]byte("shutdown")),
	}
}

func blockJournal(t *testing.T, directory string) func() {
	t.Helper()
	journal := filepath.Join(directory, "attempts.json")
	saved := filepath.Join(directory, "saved-attempts.json")
	testcheck.NoError(t, os.Rename(journal, saved))
	testcheck.NoError(t, os.Mkdir(journal, 0700))
	restore := sync.OnceFunc(func() {
		if err := os.Remove(journal); err != nil {
			t.Error(err)
			return
		}
		testcheck.Check(t, os.Rename(saved, journal))
	})
	t.Cleanup(restore)
	return restore
}

func TestServeRetainsOriginalWaitAuthorityUntilJournalRecovers(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	// A Unix socket path must stay short, so the state lives outside t.TempDir.
	directory, err := os.MkdirTemp("", "frame-shutdown-")
	testcheck.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(directory) })
	socket := filepath.Join(directory, "socket")
	stopping := make(chan os.Signal, 1)
	diagnostic := shutdownDiagnostic{observed: make(chan string, 1)}
	done := make(chan struct{})
	var serveErr error
	go func() {
		serveErr = serve(runner.Config{Directory: directory}, socket, stopping, diagnostic)
		close(done)
	}()
	var restore func()
	t.Cleanup(func() {
		if restore != nil {
			restore()
		}
		for {
			select {
			case <-done:
				return
			case stopping <- os.Interrupt:
			}
		}
	})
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
		case <-done:
			t.Fatalf("runner stopped before readiness: %v", serveErr)
		case <-ctx.Done():
			t.Fatal(context.Cause(ctx))
		case <-ticker.C:
		}
	}
	testcheck.NoError(t, client.Fence(ctx, 1))
	request := shutdownChild(t, identity.ID)
	if observed, err := client.Launch(ctx, request); err != nil || observed.State != runner.Running {
		t.Fatalf("launch original child: %+v %v", observed, err)
	}
	restore = blockJournal(t, directory)
	stopping <- os.Interrupt
	select {
	case line := <-diagnostic.observed:
		if !strings.Contains(line, "shutdown remains unconfirmed") {
			t.Fatalf("missing unfinished-shutdown diagnostic: %q", line)
		}
	case <-done:
		t.Fatalf("unconfirmed shutdown destroyed its original owner: %v", serveErr)
	case <-ctx.Done():
		t.Fatal(context.Cause(ctx))
	}
	if replacement, err := runner.Open(runner.Config{Directory: directory}); err == nil {
		_ = replacement.Close()
		t.Fatal("unconfirmed shutdown released directory authority")
	}
	restore()
	stopping <- os.Interrupt
	testcheck.Await(t, ctx, done, "restored journal did not complete original shutdown")
	testcheck.NoError(t, serveErr)
	reopened, err := runner.Open(runner.Config{Directory: directory})
	testcheck.NoError(t, err)
	defer reopened.Close()
	observed, err := reopened.Inspect(ctx, request.AttemptRef)
	if err != nil || observed.State != runner.Exited || observed.ProofID == "" || observed.RunnerID != identity.ID {
		t.Fatalf("original Wait proof did not survive shutdown: %+v %v", observed, err)
	}
}
