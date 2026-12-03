//go:build linux || windows

package runner

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const treeTestRole = "FRAME_RUNNER_TREE_ROLE"
const treeReady = "descendant-ready"
const treeReleaseParent = "release-parent"
const treeProbe = "probe-descendant"
const treeAlive = "descendant-alive"

func testContainedDescendantExit(t *testing.T, config Config, proof string) {
	t.Helper()
	config.Directory = filepath.Join(t.TempDir(), "state")
	server, err := Open(config)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := server.Close(); err != nil {
			t.Error(err)
		}
	}()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if err := server.Fence(ctx, 1); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	request := launchFixture(t, server, "tree-descendants", 1, dir)
	request.Args = []string{"-test.run=^TestTreePeer$"}
	request.Env = append(request.Env, treeTestRole+"=parent")
	accepted, err := server.Launch(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	awaitOriginalChild := observeOriginalChild(t, accepted.PID)
	if err := waitForTreeFixture(ctx, filepath.Join(dir, treeReady)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, treeReleaseParent), nil, 0600); err != nil {
		t.Fatal(err)
	}
	awaitOriginalChild()
	if err := os.WriteFile(filepath.Join(dir, treeProbe), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := waitForTreeFixture(ctx, filepath.Join(dir, treeAlive)); err != nil {
		t.Fatal(err)
	}
	before, err := server.Inspect(ctx, request.AttemptRef)
	if err != nil || before.State != Running || before.ProofID != "" {
		t.Fatalf("direct child exit released a populated tree: %+v, %v", before, err)
	}
	snapshots, err := filepath.Glob(filepath.Join(server.config.Directory, executableSnapshotPrefix+"*"))
	if err != nil || len(snapshots) != 1 {
		t.Fatalf("populated tree failed to retain its executable: %v, %v", snapshots, err)
	}
	exit, err := server.CloseAttempt(ctx, request.AttemptRef)
	if err != nil || exit.State != Exited || exit.ProofID == "" || !strings.Contains(exit.Reason, proof) {
		t.Fatalf("original tree exit did not become a proof: %+v, %v", exit, err)
	}
	if _, err := os.Stat(snapshots[0]); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("empty tree retained its executable: %v", err)
	}
}

func TestTreePeer(t *testing.T) {
	switch os.Getenv(treeTestRole) {
	case "parent":
		child := exec.Command(os.Args[0], "-test.run=^TestTreePeer$")
		child.Env = append(os.Environ(), treeTestRole+"=descendant")
		if err := child.Start(); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		if err := waitForTreeFixture(ctx, treeReleaseParent); err != nil {
			t.Fatal(err)
		}
	case "descendant":
		if err := os.WriteFile(treeReady, nil, 0600); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		if err := waitForTreeFixture(ctx, treeProbe); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(treeAlive, nil, 0600); err != nil {
			t.Fatal(err)
		}
		<-ctx.Done()
	}
}

func waitForTreeFixture(ctx context.Context, filename string) error {
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		if _, err := os.Stat(filename); !errors.Is(err, os.ErrNotExist) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
		}
	}
}
