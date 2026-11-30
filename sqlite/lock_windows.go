package sqlite

import (
	"errors"
	"os"

	"github.com/Tangerg/frame/internal/localfile"
	"golang.org/x/sys/windows"
)

func acquireAuthority(path string) (*os.File, error) {
	// Without write or delete sharing, another authority cannot open or
	// replace the original lock while this handle owns it.
	lock, err := localfile.OpenAuthorityFile(path+authorityLockSuffix, windows.FILE_SHARE_READ)
	if err != nil {
		return nil, err
	}
	database, err := localfile.OpenAuthorityFile(path, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE)
	if err != nil {
		return nil, errors.Join(err, lock.Close())
	}
	if err := database.Close(); err != nil {
		return nil, errors.Join(err, lock.Close())
	}
	return lock, nil
}

func releaseAuthority(file *os.File) error { return file.Close() }
