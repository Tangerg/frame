package runner

import (
	"errors"
	"os/exec"
)

var errWindowsJobUnavailable = errors.New("runner: Job Objects need Windows")

type processGroup interface {
	start(*exec.Cmd) error
	kill(*exec.Cmd) error
	awaitEmpty() error
	conclusion() string
	remove() error
}

func (c Config) createGroup() (processGroup, error) {
	switch {
	case c.WindowsJobs:
		return createWindowsJob()
	case c.CgroupRoot != "":
		return createCgroup(c.CgroupRoot)
	default:
		return directChild{}, nil
	}
}

type directChild struct{}

func (directChild) start(command *exec.Cmd) error { return command.Start() }
func (directChild) kill(command *exec.Cmd) error  { return requestChildTermination(command) }
func (directChild) awaitEmpty() error             { return nil }
func (directChild) conclusion() string            { return "the process ended" }
func (directChild) remove() error                 { return nil }
