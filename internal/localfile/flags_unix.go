//go:build unix

package localfile

import (
	"syscall"
)

// Without it, opening a FIFO waits for a writer.
const nonblocking = syscall.O_NONBLOCK
