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

	"golang.org/x/sys/unix"
)

const cgroupTestRoot = "FRAME_RUNNER_TEST_CGROUP"
const cgroupTestRole = "FRAME_RUNNER_CGROUP_ROLE"
const cgroupReady = "descendant-ready"
const cgroupReleaseParent = "release-parent"
const cgroupProbe = "probe-descendant"
const cgroupAlive = "descendant-alive"

func TestCgroupExitWaitsForActualDescendants(t *testing.T) {
	root := os.Getenv(cgroupTestRoot)
	if root == "" {
		t.Skip("set FRAME_RUNNER_TEST_CGROUP to a private Linux cgroup v2 subtree")
	}
	server, err := Open(Config{Directory: t.TempDir(), CgroupRoot: root})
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
	request := launchFixture(t, server, "cgroup-descendants", 1, dir)
	request.Args = []string{"-test.run=^TestCgroupPeer$"}
	request.Env = append(os.Environ(), cgroupTestRole+"=parent")
	accepted, err := server.Launch(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := unix.PidfdOpen(accepted.PID, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(pid)
	if err := waitForCgroupFixture(ctx, filepath.Join(dir, cgroupReady)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, cgroupReleaseParent), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if n, err := unix.Poll([]unix.PollFd{{Fd: int32(pid), Events: unix.POLLIN}}, 5000); err != nil || n != 1 {
		t.Fatalf("original direct child did not exit: %d, %v", n, err)
	}
	if err := os.WriteFile(filepath.Join(dir, cgroupProbe), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := waitForCgroupFixture(ctx, filepath.Join(dir, cgroupAlive)); err != nil {
		t.Fatal(err)
	}
	before, err := server.Inspect(ctx, request.AttemptID)
	if err != nil || before.State != Running || before.ProofID != "" {
		t.Fatalf("direct child exit released a populated cgroup: %+v, %v", before, err)
	}
	snapshots, err := filepath.Glob(filepath.Join(server.config.Directory, executableSnapshotPrefix+"*"))
	if err != nil || len(snapshots) != 1 {
		t.Fatalf("populated cgroup failed to retain its executable: %v, %v", snapshots, err)
	}
	exit, err := server.CloseAttempt(ctx, request.AttemptRef)
	if err != nil || exit.State != Exited || exit.ProofID == "" || !strings.Contains(exit.Reason, "cgroup released") {
		t.Fatalf("original cgroup exit did not become a proof: %+v, %v", exit, err)
	}
	if _, err := os.Stat(snapshots[0]); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("empty cgroup retained its executable: %v", err)
	}
}

func TestCgroupPeer(t *testing.T) {
	switch os.Getenv(cgroupTestRole) {
	case "parent":
		child := exec.Command(os.Args[0], "-test.run=^TestCgroupPeer$")
		child.Env = append(os.Environ(), cgroupTestRole+"=descendant")
		if err := child.Start(); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		if err := waitForCgroupFixture(ctx, cgroupReleaseParent); err != nil {
			t.Fatal(err)
		}
	case "descendant":
		if err := os.WriteFile(cgroupReady, nil, 0600); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		if err := waitForCgroupFixture(ctx, cgroupProbe); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(cgroupAlive, nil, 0600); err != nil {
			t.Fatal(err)
		}
		<-ctx.Done()
	}
}

func waitForCgroupFixture(ctx context.Context, filename string) error {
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
