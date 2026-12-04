package distribution

import (
	"io/fs"
	"os"

	"github.com/Tangerg/frame/internal/localfile"
)

// Windows has no POSIX permission bits: only the read-only attribute, which
// Go maps to the owner write bit, survives, and executability is not a mode.
const enforcesExecutableBit = false

func modesMatch(actual, expected fs.FileMode) bool {
	return actual&ownerWriteBit == expected&ownerWriteBit
}

// Flushing needs a writable handle on Windows, so staged contents are flushed
// before the file is sealed read-only.
func flushStaged(file *os.File) error { return file.Sync() }

func sealMode(root *os.Root, name string, _ *os.File, mode fs.FileMode) error {
	return root.Chmod(name, mode)
}

func (s *storeAuthority) renameRelease(from, to string) error {
	return localfile.RenameWriteThrough(s.root, from, to)
}
