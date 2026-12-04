//go:build !windows

package runner

import (
	"os"
	"path/filepath"

	"github.com/Tangerg/frame/internal/localfile"
)

func commitRecord(root *os.Root, staged, name string) error {
	if err := root.Rename(staged, name); err != nil {
		return err
	}
	parent := filepath.Dir(name)
	if parent != "." {
		if err := localfile.SyncDirectory(root, parent); err != nil {
			return err
		}
	}
	return localfile.SyncDirectory(root, ".")
}
