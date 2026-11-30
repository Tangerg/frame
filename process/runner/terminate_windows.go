package runner

import (
	"errors"
	"os"

	"golang.org/x/sys/windows"
)

func terminateProcess(process *os.Process) error {
	var termination error
	err := process.WithHandle(func(original uintptr) {
		handle := windows.Handle(original)
		termination = windows.TerminateProcess(handle, 1)
		if !errors.Is(termination, windows.ERROR_ACCESS_DENIED) {
			return
		}
		// TerminateProcess also reports access denied after exit. Only the
		// original signaled handle makes that an already stopped request.
		state, err := windows.WaitForSingleObject(handle, 0)
		if err != nil {
			termination = errors.Join(termination, err)
		} else if state == windows.WAIT_OBJECT_0 {
			termination = os.ErrProcessDone
		}
	})
	if err == nil {
		return termination
	}
	if errors.Is(err, os.ErrNoHandle) {
		return err
	}
	// Wait alone can retire the handle of an admitted child before the Runner
	// publishes its observation. The caller still joins that original Wait.
	return os.ErrProcessDone
}
