package sqlite

import (
	"errors"
	"os"

	"golang.org/x/sys/windows"
)

func acquireAuthority(path string) (*os.File, error) {
	// Without write or delete sharing, another authority cannot open or
	// replace the original lock while this handle owns it.
	lock, err := openAuthorityFile(path+authorityLockSuffix, windows.FILE_SHARE_READ)
	if err != nil {
		return nil, err
	}
	database, err := openAuthorityFile(path, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE)
	if err != nil {
		return nil, errors.Join(err, lock.Close())
	}
	if err := database.Close(); err != nil {
		return nil, errors.Join(err, lock.Close())
	}
	return lock, nil
}

func releaseAuthority(file *os.File) error { return file.Close() }

func openAuthorityFile(path string, sharing uint32) (*os.File, error) {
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
		return nil, errors.Join(errors.New("sqlite: database authority refuses non-regular or hard-linked files"), file.Close())
	}
	return file, nil
}
