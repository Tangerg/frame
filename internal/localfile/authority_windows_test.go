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
	if err := os.Remove(path); err == nil {
		t.Fatal("a held directory lock was removed")
	}
	if err := os.Rename(path, path+".replaced"); err == nil {
		t.Fatal("a held directory lock was replaced")
	}
}
