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
	// CreateProcess grants termination access on the original child handle.
	// A retiring child can refuse a second termination before it signals exit;
	// Wait alone owns exit evidence, including after it retires the handle.
	if err != nil || errors.Is(termination, windows.ERROR_ACCESS_DENIED) {
		return nil
	}
	return termination
}
