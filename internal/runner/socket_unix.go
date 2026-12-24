//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

package runner

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"syscall"

	"github.com/Tangerg/frame/internal/localfile"
)

// Pathname sockets reserve one terminating NUL in the platform sockaddr.
func socketPathLimit() int { return len(syscall.RawSockaddrUnix{}.Path) - 1 }

func dialControl(ctx context.Context, path string) (net.Conn, error) {
	return (&net.Dialer{}).DialContext(ctx, "unix", path)
}

type unixControl struct {
	*net.UnixListener
	root     *os.Root
	name     string
	original os.FileInfo
}

func (l *unixControl) current() (os.FileInfo, error) {
	current, err := l.root.Lstat(l.name)
	if err != nil {
		return nil, err
	}
	if !os.SameFile(l.original, current) {
		return nil, fmt.Errorf("%w: the socket %s was replaced", ErrConflict, l.name)
	}
	return current, nil
}

func (l *unixControl) verify() error {
	const nonOwnerSocketPermissions os.FileMode = 0077
	info, err := l.current()
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSocket == 0 || info.Mode().Perm()&nonOwnerSocketPermissions != 0 {
		return fmt.Errorf("runner: other users have access to the socket %s", l.name)
	}
	return nil
}

func (l *unixControl) Close() error {
	closeErr := l.UnixListener.Close()
	_, err := l.current()
	switch {
	case errors.Is(err, os.ErrNotExist), errors.Is(err, ErrConflict):
		return closeErr
	case err != nil:
		return errors.Join(closeErr, err)
	default:
		return errors.Join(closeErr, l.root.Remove(l.name))
	}
}

func listenControl(root *os.Root, path string) (net.Listener, func() error, error) {
	name := filepath.Base(path)
	if info, err := root.Lstat(name); err == nil {
		if info.Mode()&os.ModeSocket == 0 {
			return nil, nil, fmt.Errorf("runner: %s exists and is not a socket", path)
		}
		if err := root.Remove(name); err != nil {
			return nil, nil, err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, nil, err
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return nil, nil, err
	}
	listener.SetUnlinkOnClose(false)
	original, err := root.Lstat(name)
	if err != nil {
		return nil, nil, errors.Join(err, listener.Close())
	}
	owned := &unixControl{UnixListener: listener, root: root, name: name, original: original}
	if err := root.Chmod(name, localfile.PrivateFileMode); err != nil {
		return nil, nil, errors.Join(err, owned.Close())
	}
	return owned, owned.verify, nil
}
