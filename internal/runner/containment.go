package runner

import (
	"errors"
	"os/exec"
)

const directExit = "the process ended"

var errWindowsJobUnavailable = errors.New("runner: Job Objects need Windows")

type processGroup interface {
	start(*exec.Cmd) error
	kill(*exec.Cmd) error
	awaitEmpty() error
	conclusion() string
	remove() error
}

func (c Config) createGroup() (processGroup, error) {
	if c.WindowsJobs {
		return createWindowsJob()
	}
	if c.CgroupRoot != "" {
		return createCgroup(c.CgroupRoot)
	}
	return nil, nil
}
