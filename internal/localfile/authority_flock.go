//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

package localfile

import (
	"errors"
	"os"
	"syscall"
)

func LockFile(path string) (*os.File, error) {
	file, err := openAuthority(path)
	if err != nil {
		return nil, err
	}
	return lock(file, path)
}

func LockDirectory(root *os.Root) (*os.File, error) {
	directory, err := root.Open(".")
	if err != nil {
		return nil, err
	}
	return lock(directory, root.Name())
}

func AdmitFile(path string) error {
	file, err := openAuthority(path)
	if err != nil {
		return err
	}
	return file.Close()
}

func lock(file *os.File, path string) (*os.File, error) {
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		if errors.Is(err, syscall.EWOULDBLOCK) {
			err = ErrLocked
		}
		return nil, errors.Join(lockError(path, err), file.Close())
	}
	return file, nil
}

func openAuthority(path string) (*os.File, error) {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, PrivateFileMode)
	if err != nil {
		return nil, err
	}
	info, err := file.Stat()
	if err != nil {
		return nil, errors.Join(err, file.Close())
	}
	if !info.Mode().IsRegular() || info.Sys().(*syscall.Stat_t).Nlink != 1 {
		return nil, errors.Join(lockError(path, errNotExclusive), file.Close())
	}
	return file, nil
}
