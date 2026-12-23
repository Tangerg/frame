//go:build !windows

package localfile

import (
	"errors"
	"io/fs"
	"os"
)

func SyncDirectory(root *os.Root, name string) error {
	directory, info, err := OpenEntryIn(root, name)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return errors.Join(&fs.PathError{Op: "sync directory", Path: directory.Name(), Err: fs.ErrInvalid}, directory.Close())
	}
	return errors.Join(directory.Sync(), directory.Close())
}
