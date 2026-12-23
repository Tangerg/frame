package runner

import (
	"errors"
	"os"
	"syscall"

	"github.com/Tangerg/frame/internal/localfile"
)

// A concurrent fork keeps the writable descriptor until it calls exec, and
// executing the file meanwhile fails with ETXTBSY. Locking it through another
// descriptor waits until the last copy of the writer is closed.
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
