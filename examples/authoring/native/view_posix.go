//go:build !windows

package native

import (
	"errors"
	"os"
)

func newViewFile(directory string) (*os.File, error) {
	file, err := os.CreateTemp(directory, "view-*.html")
	if err != nil {
		return nil, err
	}
	if err := os.Remove(file.Name()); err != nil {
		return nil, errors.Join(err, file.Close())
	}
	return file, nil
}
