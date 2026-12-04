//go:build !darwin && !dragonfly && !freebsd && !linux && !netbsd && !openbsd && !windows

package runner

import (
	"context"
	"errors"
	"net"
	"os"
)

var errControlUnavailable = errors.New("runner: unsupported control transport")

func socketPathLimit() int { return 0 }

func dialControl(context.Context, string) (net.Conn, error) {
	return nil, errControlUnavailable
}

func listenControl(*os.Root, string) (net.Listener, func() error, error) {
	return nil, nil, errControlUnavailable
}
