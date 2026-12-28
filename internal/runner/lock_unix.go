//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

package runner

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"

	"github.com/Tangerg/frame/internal/localfile"
)

const nonOwnerWritePermissions os.FileMode = 0o022

func verifyAuthorityPath(path string) error {
	for current := path; ; current = filepath.Dir(current) {
		info, err := os.Lstat(current)
		if err != nil {
			return err
		}
		stat, ok := info.Sys().(*syscall.Stat_t)
		if !ok || !info.IsDir() {
			return fmt.Errorf("runner: %s is not a directory", current)
		}
		uid := int(stat.Uid)
		if uid != os.Geteuid() && (current == path || uid != 0) {
			return fmt.Errorf("runner: %s belongs to another user", current)
		}
		// In a sticky directory only the owner of the directory or of an entry can
		// replace the entry.
		if info.Mode().Perm()&nonOwnerWritePermissions != 0 && (current == path || info.Mode()&os.ModeSticky == 0) {
			return fmt.Errorf("runner: other users can write to %s", current)
		}
		if current == filepath.Dir(current) {
			return nil
		}
	}
}

func createAuthorityDirectory(path string) error {
	return os.MkdirAll(path, localfile.PrivateDirectoryMode)
}
