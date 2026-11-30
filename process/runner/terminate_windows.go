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
	return errors.Join(err, termination)
}
