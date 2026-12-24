package runner

import (
	"os"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/Tangerg/frame/internal/testcheck"
)

const cgroupTestRoot = "FRAME_RUNNER_TEST_CGROUP"

func TestCgroupExitWaitsForActualDescendants(t *testing.T) {
	root := os.Getenv(cgroupTestRoot)
	if root == "" {
		t.Skip("set FRAME_RUNNER_TEST_CGROUP to a private Linux cgroup v2 subtree")
	}
	testContainedDescendantExit(t, Config{CgroupRoot: root}, "the process and its cgroup ended")
}

func observeOriginalChild(t *testing.T, pid int) func() {
	t.Helper()
	handle, err := unix.PidfdOpen(pid, 0)
	testcheck.NoError(t, err)
	t.Cleanup(func() { _ = unix.Close(handle) })
	return func() {
		if n, err := unix.Poll([]unix.PollFd{{Fd: int32(handle), Events: unix.POLLIN}}, 5000); err != nil || n != 1 {
			t.Fatalf("original direct child did not exit: %d, %v", n, err)
		}
	}
}
