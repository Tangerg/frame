//go:build !darwin && !dragonfly && !freebsd && !linux && !netbsd && !openbsd && !windows

package runner

import (
	"errors"
)

func verifyAuthorityPath(string) error {
	return errors.New("runner: this platform is not supported")
}

func createAuthorityDirectory(path string) error { return verifyAuthorityPath(path) }
