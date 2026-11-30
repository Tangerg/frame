//go:build !windows

package runner

import (
	"errors"
	"os"
	"path/filepath"
)

func commitRecord(root *os.Root, staged, name string) error {
	if err := root.Rename(staged, name); err != nil {
		return err
	}
	parent := filepath.Dir(name)
	if parent != "." {
		if err := syncDirectory(root, parent); err != nil {
			return err
		}
	}
	return syncDirectory(root, ".")
}

func syncDirectory(root *os.Root, path string) error {
	directory, err := root.Open(path)
	if err != nil {
		return err
	}
	return errors.Join(directory.Sync(), directory.Close())
}
