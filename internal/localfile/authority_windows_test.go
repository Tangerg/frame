package localfile

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/Tangerg/frame/internal/testcheck"
)

func TestWindowsDirectoryLockPinsItsFile(t *testing.T) {
	directory := t.TempDir()
	root, err := os.OpenRoot(directory)
	testcheck.NoError(t, err)
	defer root.Close()
	lock, err := LockDirectory(root)
	testcheck.NoError(t, err)
	defer lock.Close()
	path := filepath.Join(directory, directoryLockName)
	testcheck.Error(t, os.Remove(path), "a held directory lock was removed")
	testcheck.Error(t, os.Rename(path, path+".replaced"), "a held directory lock was replaced")
}
