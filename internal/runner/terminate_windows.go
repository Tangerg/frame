package runner

import (
	"errors"
	"os"
	"os/exec"

	"golang.org/x/sys/windows"
)

func requestChildTermination(child *exec.Cmd) error {
	var termination error
	err := child.Process.WithHandle(func(original uintptr) {
		termination = windows.TerminateProcess(windows.Handle(original), 1)
	})
	if errors.Is(err, os.ErrNoHandle) {
		return err
	}
	// TerminateProcess fails with ERROR_ACCESS_DENIED for a process that has
	// terminated.
	if err != nil || errors.Is(termination, windows.ERROR_ACCESS_DENIED) {
		return nil
	}
	return termination
}
