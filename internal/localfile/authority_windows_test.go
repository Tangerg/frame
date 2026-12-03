package localfile

import (
	"os"
	"path/filepath"
	"testing"
)

func TestWindowsDirectoryLockPinsItsFile(t *testing.T) {
	directory := t.TempDir()
	root, err := os.OpenRoot(directory)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	lock, err := LockDirectory(root)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	path := filepath.Join(directory, directoryLockName)
	if err := os.Remove(path); err == nil {
		t.Fatal("a held directory lock was removed")
	}
	if err := os.Rename(path, path+".replaced"); err == nil {
		t.Fatal("a held directory lock was replaced")
	}
}
