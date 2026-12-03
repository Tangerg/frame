//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

package localfile

import (
	"errors"
	"os"
	"syscall"
)

// LockFile holds an exclusive lock on the original regular file at path,
// creating it if necessary, until the returned handle closes.
func LockFile(path string) (*os.File, error) {
	file, err := openAuthority(path)
	if err != nil {
		return nil, err
	}
	return lock(file)
}

// LockDirectory locks root's actual directory inode rather than a replaceable
// child name, so moving entries cannot evade the lock.
func LockDirectory(root *os.Root) (*os.File, error) {
	directory, err := root.Open(".")
	if err != nil {
		return nil, err
	}
	return lock(directory)
}

// AdmitFile creates path if necessary and refuses anything but an original
// regular file, without keeping a descriptor that closing could later use to
// drop another owner's process-wide byte-range locks.
func AdmitFile(path string) error {
	file, err := openAuthority(path)
	if err != nil {
		return err
	}
	return file.Close()
}

func lock(file *os.File) (*os.File, error) {
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		if errors.Is(err, syscall.EWOULDBLOCK) {
			err = errors.Join(ErrLocked, err)
		}
		return nil, errors.Join(err, file.Close())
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
		return nil, errors.Join(errNotOriginal, file.Close())
	}
	return file, nil
}
