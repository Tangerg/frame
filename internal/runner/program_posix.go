//go:build !windows

package runner

func environmentKey(name string) string { return name }

func requirePlatformEnvironment(map[string]bool) error { return nil }

func executableName(name string) string { return name }
