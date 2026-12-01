//go:build !windows

package runner

const supportsWindowsJobs = false

func createWindowsJob() (processGroup, error) { return nil, errWindowsJobUnavailable }
