//go:build !linux

package runner

import (
	"errors"
	"os/exec"
)

var errCgroupUnavailable = errors.New("runner: cgroup v2 containment requires Linux")

type cgroup struct{}

func validateCgroupRoot(string) error      { return errCgroupUnavailable }
func createCgroup(string) (*cgroup, error) { return nil, errCgroupUnavailable }
func (*cgroup) configure(*exec.Cmd)        {}
func (*cgroup) kill() error                { return errCgroupUnavailable }
func (*cgroup) awaitEmpty() error          { return errCgroupUnavailable }
func (*cgroup) remove() error              { return errCgroupUnavailable }
