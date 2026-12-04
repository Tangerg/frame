//go:build !windows

package runner

import (
	"errors"
	"os"
	"os/exec"
)

func requestChildTermination(child *exec.Cmd) error {
	err := child.Process.Kill()
	if errors.Is(err, os.ErrProcessDone) {
		return nil
	}
	return err
}
