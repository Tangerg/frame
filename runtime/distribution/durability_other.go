//go:build !windows

package distribution

import (
	"errors"
	"io/fs"
	"os"
)

const enforcesExecutableBit = true

func modesMatch(actual, expected fs.FileMode) bool { return actual.Perm() == expected.Perm() }

func flushStaged(*os.File) error { return nil }

func sealMode(_ *os.Root, _ string, file *os.File, mode fs.FileMode) error {
	return errors.Join(file.Chmod(mode), file.Sync())
}

// POSIX lets rename demand write permission on the directory that it moves.
func (s *storeAuthority) renameRelease(from, to string) error { return s.root.Rename(from, to) }
