package runner

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/windows"

	"github.com/Tangerg/frame/internal/testcheck"
)

func TestWindowsRunnerPinsAuthorityAndRejectsForeignAccess(t *testing.T) {
	parent := t.TempDir()
	directory := filepath.Join(parent, "private")
	original, err := Open(Config{Directory: directory})
	testcheck.NoError(t, err)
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
	testcheck.NoError(t, original.Close())
	descriptor, err := windows.SecurityDescriptorFromString("D:P(A;OICI;FA;;;WD)")
	testcheck.NoError(t, err)
	acl, _, err := descriptor.DACL()
	testcheck.NoError(t, err)
	testcheck.NoError(t, windows.SetNamedSecurityInfo(directory, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, acl, nil))
	if wrong, err := Open(Config{Directory: directory}); err == nil {
		_ = wrong.Close()
		t.Fatal("runner accepted foreign access to its journal and socket")
	}
}

func TestWindowsStopJoinsOriginalExitBeforeAndAfterWait(t *testing.T) {
	executable, err := os.Executable()
	testcheck.NoError(t, err)
	command := exec.Command(executable, "-test.run=^$")
	testcheck.NoError(t, command.Start())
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
	if err := requestChildTermination(command); err != nil {
		t.Fatalf("the original signaled handle refused shutdown: %v", err)
	}
	if command.ProcessState != nil {
		t.Fatal("shutdown manufactured an os/exec wait result")
	}
	testcheck.NoError(t, command.Wait())
	if err := requestChildTermination(command); err != nil {
		t.Fatalf("shutdown refused the already-waited original child: %v", err)
	}
}
