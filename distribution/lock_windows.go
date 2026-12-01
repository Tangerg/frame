package distribution

import (
	"errors"
	"os"
	"path/filepath"

	framehost "github.com/Tangerg/frame/host"
	"github.com/Tangerg/frame/internal/localfile"
	"golang.org/x/sys/windows"
)

const contentLockName = ".frame-content-lock"

func lockStore(root *os.Root) (*os.File, error) {
	lock, err := localfile.OpenAuthorityFile(filepath.Join(root.Name(), contentLockName), windows.FILE_SHARE_READ)
	if errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
		return nil, errors.Join(framehost.ErrInUse, err)
	}
	if err != nil {
		return nil, err
	}
	original, err := root.Lstat(contentLockName)
	if err != nil {
		return nil, errors.Join(ErrIntegrity, err, lock.Close())
	}
	opened, err := lock.Stat()
	if err != nil || !os.SameFile(original, opened) {
		return nil, errors.Join(ErrIntegrity, err, lock.Close())
	}
	return lock, nil
}

func (s *storeAuthority) renameRelease(from, to string) error {
	return localfile.RenameWriteThrough(s.root, from, to)
}

// Windows publishes namespace moves using write-through rename. Startup only
// removes abandoned private files, which can be reclaimed again if needed.
func (*storeAuthority) syncNamespace() error { return nil }
