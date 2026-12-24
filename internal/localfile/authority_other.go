//go:build !darwin && !dragonfly && !freebsd && !linux && !netbsd && !openbsd && !windows

package localfile

import (
	"errors"
	"os"
)

func LockFile(path string) (*os.File, error)        { return nil, AdmitFile(path) }
func LockDirectory(root *os.Root) (*os.File, error) { return nil, AdmitFile(root.Name()) }
func AdmitFile(path string) error                   { return lockError(path, errors.ErrUnsupported) }
