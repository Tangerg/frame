//go:build !windows

package localfile

import (
	"errors"
	"os"
)

// SyncDirectory makes completed entry changes in the named directory of root
// durable.
func SyncDirectory(root *os.Root, name string) error {
	directory, err := root.Open(name)
	if err != nil {
		return err
	}
	return errors.Join(directory.Sync(), directory.Close())
}
