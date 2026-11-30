package runner

import (
	"os"
	"path/filepath"

	"golang.org/x/sys/windows"
)

func commitRecord(root *os.Root, staged, name string) error {
	source, err := windows.UTF16PtrFromString(filepath.Join(root.Name(), staged))
	if err != nil {
		return err
	}
	target, err := windows.UTF16PtrFromString(filepath.Join(root.Name(), name))
	if err != nil {
		return err
	}
	return windows.MoveFileEx(source, target, windows.MOVEFILE_REPLACE_EXISTING|windows.MOVEFILE_WRITE_THROUGH)
}
