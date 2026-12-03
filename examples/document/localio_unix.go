//go:build unix

package document

import "syscall"

// A FIFO may replace a checked path. Opening must not wait for a writer before
// the regular-file check.
const nonblockingOpen = syscall.O_NONBLOCK
