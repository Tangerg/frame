//go:build !windows

package native

import (
	"errors"
	"os"
)

// Remove the name before publishing any bytes. Closing the last descriptor
// releases the original file even if the directory or name is reused.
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
