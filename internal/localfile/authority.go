package localfile

import (
	"errors"
	"io/fs"
)

var ErrLocked = errors.New("it is already locked")

var errNotExclusive = errors.New("it is not a regular file with a single name")

func lockError(path string, err error) error {
	return &fs.PathError{Op: "lock", Path: path, Err: err}
}
