package runner

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"

	"github.com/Microsoft/go-winio"
	"github.com/Tangerg/frame/sdk/go/value"
	"golang.org/x/sys/windows"
)

const runnerPipePrefix = `\\.\pipe\frame-runner-`

func socketPathLimit() int { return windows.MAX_PATH - 1 }

func listenControl(_ *os.Root, path string) (net.Listener, func() error, error) {
	name, user, err := controlPipe(path)
	if err != nil {
		return nil, nil, err
	}
	sid := user.String()
	listener, err := winio.ListenPipe(name, &winio.PipeConfig{
		SecurityDescriptor: fmt.Sprintf("O:%sD:P(A;;GA;;;%s)", sid, sid),
	})
	return listener, nil, err
}

func dialControl(ctx context.Context, path string) (net.Conn, error) {
	name, user, err := controlPipe(path)
	if err != nil {
		return nil, err
	}
	connection, err := winio.DialPipeContext(ctx, name)
	if err != nil {
		return nil, err
	}
	// A predictable pipe name is routing information. Authenticate the exact
	// kernel object before writing credentials or an attempt to it.
	handle := windows.Handle(connection.(interface{ Fd() uintptr }).Fd())
	descriptor, err := windows.GetSecurityInfo(handle, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION)
	if err != nil {
		return nil, errors.Join(err, connection.Close())
	}
	owner, _, err := descriptor.Owner()
	if err != nil {
		return nil, errors.Join(err, connection.Close())
	}
	if !owner.Equals(user) {
		return nil, errors.Join(errors.New("runner: untrusted control pipe owner"), connection.Close())
	}
	return connection, nil
}

func controlPipe(path string) (string, *windows.SID, error) {
	directory, err := os.Open(filepath.Dir(path))
	if err != nil {
		return "", nil, err
	}
	var info windows.ByHandleFileInformation
	err = windows.GetFileInformationByHandle(windows.Handle(directory.Fd()), &info)
	if err := errors.Join(err, directory.Close()); err != nil {
		return "", nil, err
	}
	identity, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return "", nil, err
	}
	name := fmt.Sprintf("%d:%d:%d:%s", info.VolumeSerialNumber, info.FileIndexHigh, info.FileIndexLow, strings.ToLower(filepath.Base(path)))
	return runnerPipePrefix + value.Hash([]byte(name)).String(), identity.User.Sid, nil
}
