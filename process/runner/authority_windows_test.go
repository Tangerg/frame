package runner

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func TestWindowsRunnerPinsAuthorityAndRejectsForeignAccess(t *testing.T) {
	parent := t.TempDir()
	directory := filepath.Join(parent, "private")
	original, err := Open(Config{Directory: directory})
	if err != nil {
		t.Fatal(err)
	}
	defer original.Close()
	if competing, err := Open(Config{Directory: directory}); !errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
		if competing != nil {
			_ = competing.Close()
		}
		t.Fatalf("competing authority was not rejected by the original handle: %v", err)
	}
	if err := os.Rename(directory, filepath.Join(parent, "replacement")); err == nil {
		t.Fatal("windows replaced a live authority path")
	}
	if err := original.Close(); err != nil {
		t.Fatal(err)
	}
	descriptor, err := windows.SecurityDescriptorFromString("D:P(A;OICI;FA;;;WD)")
	if err != nil {
		t.Fatal(err)
	}
	acl, _, err := descriptor.DACL()
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetNamedSecurityInfo(directory, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, acl, nil); err != nil {
		t.Fatal(err)
	}
	if wrong, err := Open(Config{Directory: directory}); err == nil {
		_ = wrong.Close()
		t.Fatal("runner accepted foreign access to its journal and socket")
	}
}

func TestWindowsStopJoinsOriginalExitBeforeAndAfterWait(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	command := exec.Command(executable, "-test.run=^$")
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if command.ProcessState == nil {
			_ = command.Process.Kill()
			_ = command.Wait()
		}
	}()
	var signal uint32
	var waitErr error
	timeout := uint32((10 * time.Second).Milliseconds())
	if err := command.Process.WithHandle(func(handle uintptr) {
		signal, waitErr = windows.WaitForSingleObject(windows.Handle(handle), timeout)
	}); err != nil || waitErr != nil || signal != windows.WAIT_OBJECT_0 {
		t.Fatalf("original process did not signal exit: %d, %v", signal, errors.Join(err, waitErr))
	}
	if err := terminateProcess(command.Process); !errors.Is(err, os.ErrProcessDone) {
		t.Fatalf("the original signaled handle refused shutdown: %v", err)
	}
	if command.ProcessState != nil {
		t.Fatal("shutdown manufactured an os/exec wait result")
	}
	if err := command.Wait(); err != nil {
		t.Fatal(err)
	}
	if err := terminateProcess(command.Process); !errors.Is(err, os.ErrProcessDone) {
		t.Fatalf("shutdown refused the already-waited original child: %v", err)
	}
}
