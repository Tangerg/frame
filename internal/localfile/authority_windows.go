package localfile

import (
	"errors"
	"os"
	"path/filepath"

	"golang.org/x/sys/windows"
)

// On Windows a handle that denies others to write to a directory also denies the
// owner's own writes inside it, so a file holds the lock.
const directoryLockName = ".frame-lock"

var errReplaced = errors.New("another directory has taken its place")

func LockFile(path string) (*os.File, error) {
	file, err := openAuthority(path, windows.FILE_SHARE_READ)
	if errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
		return nil, lockError(path, ErrLocked)
	}
	return file, err
}

func LockDirectory(root *os.Root) (*os.File, error) {
	lock, err := LockFile(filepath.Join(root.Name(), directoryLockName))
	if err != nil {
		return nil, err
	}
	original, err := root.Lstat(directoryLockName)
	if err != nil {
		return nil, errors.Join(err, lock.Close())
	}
	opened, err := lock.Stat()
	if err != nil {
		return nil, errors.Join(err, lock.Close())
	}
	if !os.SameFile(original, opened) {
		return nil, errors.Join(lockError(root.Name(), errReplaced), lock.Close())
	}
	return lock, nil
}

func AdmitFile(path string) error {
	file, err := openAuthority(path, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE)
	if err != nil {
		return err
	}
	return file.Close()
}

func openAuthority(path string, sharing uint32) (*os.File, error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	handle, err := windows.CreateFile(name, windows.GENERIC_READ|windows.GENERIC_WRITE, sharing, nil,
		windows.OPEN_ALWAYS, windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return nil, lockError(path, err)
	}
	file := os.NewFile(uintptr(handle), path)
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(handle, &info); err != nil {
		return nil, errors.Join(lockError(path, err), file.Close())
	}
	if info.NumberOfLinks != 1 || info.FileAttributes&(windows.FILE_ATTRIBUTE_DIRECTORY|windows.FILE_ATTRIBUTE_REPARSE_POINT|windows.FILE_ATTRIBUTE_DEVICE) != 0 {
		return nil, errors.Join(lockError(path, errNotExclusive), file.Close())
	}
	return file, nil
}
