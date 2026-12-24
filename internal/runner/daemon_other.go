//go:build !darwin && !dragonfly && !freebsd && !linux && !netbsd && !openbsd

package runner

import (
	"errors"
	"os/exec"
)

func detachDaemon(*exec.Cmd) error {
	return errors.New("runner: a Host cannot start the runner on this platform; start it separately")
}

func interruptedExit(error) bool { return false }
