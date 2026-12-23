package runner

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/Tangerg/frame/sdk/go"
)

const systemRootKey = "systemroot"

// Windows compares environment names case-insensitively.
func environmentKey(name string) string { return strings.ToLower(name) }

// Go copies the runner's own SystemRoot into a child that is given none.
func requirePlatformEnvironment(names map[string]bool) error {
	if !names[systemRootKey] {
		return fmt.Errorf("%w: runner requires an explicit SystemRoot on Windows", frame.ErrInvalid)
	}
	return nil
}

// Windows recognizes a program by its extension.
func executableName(name string) string {
	if filepath.Ext(name) == "" {
		return name + ".exe"
	}
	return name
}
