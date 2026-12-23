//go:build unix

package document

import "syscall"

// Without it, opening a FIFO waits for a writer.
const nonblockingOpen = syscall.O_NONBLOCK
