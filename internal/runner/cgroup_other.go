//go:build !linux

package runner

import "errors"

var errCgroupUnavailable = errors.New("runner: a cgroup root needs Linux")

func validateCgroupRoot(string) error           { return errCgroupUnavailable }
func createCgroup(string) (processGroup, error) { return nil, errCgroupUnavailable }
