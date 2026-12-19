package runner

import (
	"errors"
	"os"
	"syscall"

	"github.com/Tangerg/frame/internal/localfile"
)

// A concurrent fork can inherit the writable snapshot until exec closes
// descriptors. Closing only our copy can then leave execve reporting ETXTBSY.
// The lock belongs to that open file description. A separate reader can
// acquire its lock once the last inherited writer closes.
func closeExecutable(root *os.Root, path string, writer *os.File) error {
	if err := syscall.Flock(int(writer.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return errors.Join(err, writer.Close())
	}
	if err := writer.Close(); err != nil {
		return err
	}
	reader, _, err := localfile.OpenRegularIn(root, path)
	if err != nil {
		return err
	}
	return errors.Join(syscall.Flock(int(reader.Fd()), syscall.LOCK_SH), reader.Close())
}
