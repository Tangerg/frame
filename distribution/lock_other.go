//go:build !darwin && !dragonfly && !freebsd && !linux && !netbsd && !openbsd && !windows

package distribution

import (
	"errors"
	"os"
)

func lockStore(*os.Root) (*os.File, error) {
	return nil, errors.New("distribution: this platform has no supported directory authority lock")
}
