package runner

import (
	"testing"

	"golang.org/x/sys/windows"
)

func TestWindowsJobExitWaitsForActualDescendants(t *testing.T) {
	testContainedDescendantExit(t, Config{WindowsJobs: true}, "windows job released")
}

func observeOriginalChild(t *testing.T, pid int) func() {
	t.Helper()
	handle, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(pid))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = windows.CloseHandle(handle) })
	return func() {
		state, err := windows.WaitForSingleObject(handle, 5000)
		if err != nil || state != windows.WAIT_OBJECT_0 {
			t.Fatalf("original direct child did not exit: %d, %v", state, err)
		}
	}
}
