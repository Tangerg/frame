package runner

import (
	"bytes"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"

	"golang.org/x/sys/unix"
)

type cgroup struct {
	path      string
	directory *os.File
}

func validateCgroupRoot(path string) error {
	var filesystem unix.Statfs_t
	if err := unix.Statfs(path, &filesystem); err != nil {
		return err
	}
	if filesystem.Type != unix.CGROUP2_SUPER_MAGIC {
		return errors.New("runner: process containment requires a delegated cgroup v2 directory")
	}
	return nil
}

func createCgroup(root string) (*cgroup, error) {
	path, err := os.MkdirTemp(root, "frame-")
	if err != nil {
		return nil, err
	}
	directory, err := os.Open(path)
	if err != nil {
		return nil, errors.Join(err, os.Remove(path))
	}
	return &cgroup{path: path, directory: directory}, nil
}

func (c *cgroup) configure(command *exec.Cmd) {
	command.SysProcAttr = &syscall.SysProcAttr{UseCgroupFD: true, CgroupFD: int(c.directory.Fd())}
}

func (c *cgroup) kill() error {
	file, err := os.OpenFile(filepath.Join(c.path, "cgroup.kill"), os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	_, err = io.WriteString(file, "1")
	return errors.Join(err, file.Close())
}

func (c *cgroup) awaitEmpty() error {
	events, err := os.Open(filepath.Join(c.path, "cgroup.events"))
	if err != nil {
		return err
	}
	defer events.Close()
	for {
		if _, err := events.Seek(0, io.SeekStart); err != nil {
			return err
		}
		raw, err := io.ReadAll(events)
		if err != nil {
			return err
		}
		populated := false
		for line := range bytes.Lines(raw) {
			line = bytes.TrimSpace(line)
			if bytes.Equal(line, []byte("populated 0")) {
				return nil
			}
			if bytes.Equal(line, []byte("populated 1")) {
				populated = true
			}
		}
		if !populated {
			return errors.New("runner: cgroup events lack populated state")
		}
		// The kernel owns descendant membership and signals populated changes.
		fd := unix.PollFd{Fd: int32(events.Fd()), Events: unix.POLLPRI}
		if _, err := unix.Poll([]unix.PollFd{fd}, -1); err != nil && !errors.Is(err, unix.EINTR) {
			return err
		}
	}
}

func (c *cgroup) remove() error {
	return errors.Join(c.directory.Close(), os.Remove(c.path))
}
