//go:build !windows

package distribution

import (
	"errors"
	"io/fs"
	"os"
)

const enforcesExecutableBit = true

func modesMatch(actual, expected fs.FileMode) bool { return actual.Perm() == expected.Perm() }

// Sealing flushes each file, so staging does not.
func flushStaged(*os.File) error { return nil }

func sealMode(_ *os.Root, _ string, file *os.File, mode fs.FileMode) error {
	return errors.Join(file.Chmod(mode), file.Sync())
}

func syncDirectory(root *os.Root) error {
	directory, err := root.Open(".")
	if err != nil {
		return err
	}
	return errors.Join(directory.Sync(), directory.Close())
}

func (s *storeAuthority) renameRelease(from, to string) error { return s.root.Rename(from, to) }
func (s *storeAuthority) syncNamespace() error                { return s.lock.Sync() }
