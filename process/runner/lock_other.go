//go:build !darwin && !dragonfly && !freebsd && !linux && !netbsd && !openbsd && !windows

package runner

import (
	"errors"
	"os"
)

func verifyAuthorityPath(string) error {
	return errors.New("runner: unsupported authority directory")
}
func createAuthorityDirectory(path string) error { return verifyAuthorityPath(path) }
func lockDirectory(*os.Root) (*os.File, error) {
	return nil, errors.New("runner: this platform has no supported execution authority lock")
}
