//go:build !darwin && !dragonfly && !freebsd && !linux && !netbsd && !openbsd && !windows

package localfile

import (
	"errors"
	"os"
)

// Platforms without a supported lock fail closed rather than claiming
// exclusive ownership.
var errUnsupportedLock = errors.New("localfile: this platform has no supported authority lock")

func LockFile(string) (*os.File, error)        { return nil, errUnsupportedLock }
func LockDirectory(*os.Root) (*os.File, error) { return nil, errUnsupportedLock }
func AdmitFile(string) error                   { return errUnsupportedLock }
