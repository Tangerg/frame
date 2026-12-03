package localfile

import (
	"errors"
	"os"
	"path/filepath"

	"golang.org/x/sys/windows"
)

// directoryLockName is the file whose handle excludes other owners of a
// directory: Windows cannot lock a directory handle without also excluding
// the owner's own writes inside it.
const directoryLockName = ".frame-lock"

// LockFile holds the original regular file at path, creating it if necessary,
// without write or delete sharing until the returned handle closes. No other
// owner can open or replace it meanwhile.
func LockFile(path string) (*os.File, error) {
	file, err := openAuthority(path, windows.FILE_SHARE_READ)
	if errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
		return nil, errors.Join(ErrLocked, err)
	}
	return file, err
}

// LockDirectory holds root's lock file. The name is resolved again by path, so
// the opened file must be the entry inside the original root.
func LockDirectory(root *os.Root) (*os.File, error) {
	lock, err := LockFile(filepath.Join(root.Name(), directoryLockName))
	if err != nil {
		return nil, err
	}
	original, err := root.Lstat(directoryLockName)
	if err != nil {
		return nil, errors.Join(errNotOriginal, err, lock.Close())
	}
	opened, err := lock.Stat()
	if err != nil || !os.SameFile(original, opened) {
		return nil, errors.Join(errNotOriginal, err, lock.Close())
	}
	return lock, nil
}

// AdmitFile creates path if necessary and refuses anything but an original
// regular file. Sharing reads and writes leaves the file to its live owner.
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
		return nil, err
	}
	file := os.NewFile(uintptr(handle), path)
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(handle, &info); err != nil {
		return nil, errors.Join(err, file.Close())
	}
	if info.NumberOfLinks != 1 || info.FileAttributes&(windows.FILE_ATTRIBUTE_DIRECTORY|windows.FILE_ATTRIBUTE_REPARSE_POINT|windows.FILE_ATTRIBUTE_DEVICE) != 0 {
		return nil, errors.Join(errNotOriginal, file.Close())
	}
	return file, nil
}
