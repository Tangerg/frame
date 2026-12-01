package runner

import (
	"bytes"
	"errors"
	"io"
	"os"
	"os/exec"
	"syscall"

	"golang.org/x/sys/unix"
)

type cgroup struct {
	path      string
	directory *os.File
}

func validateCgroupRoot(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return errors.New("runner: cgroup root must be a directory")
	}
	var filesystem unix.Statfs_t
	if err := unix.Statfs(path, &filesystem); err != nil {
		return err
	}
	if filesystem.Type != unix.CGROUP2_SUPER_MAGIC {
		return errors.New("runner: process containment requires a delegated cgroup v2 directory")
	}
	return nil
}

func createCgroup(root string) (processGroup, error) {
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

func (c *cgroup) start(command *exec.Cmd) error {
	command.SysProcAttr = &syscall.SysProcAttr{UseCgroupFD: true, CgroupFD: int(c.directory.Fd())}
	return command.Start()
}

func (c *cgroup) kill(*exec.Cmd) error {
	file, err := c.open("cgroup.kill", unix.O_WRONLY)
	if err != nil {
		return err
	}
	_, err = io.WriteString(file, "1")
	return errors.Join(err, file.Close())
}

func (*cgroup) conclusion() string { return "cgroup released after direct child exit" }

func (c *cgroup) awaitEmpty() error {
	events, err := c.open("cgroup.events", unix.O_RDONLY)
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

// Joining and killing must address the directory descriptor that placed the
// original child, regardless of what the current pathname resolves to.
func (c *cgroup) open(name string, flags int) (*os.File, error) {
	fd, err := unix.Openat(int(c.directory.Fd()), name, flags|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open cgroup control", Path: name, Err: err}
	}
	return os.NewFile(uintptr(fd), name), nil
}

func (c *cgroup) remove() error {
	original, err := c.directory.Stat()
	if err != nil {
		return errors.Join(err, c.directory.Close())
	}
	current, err := os.Lstat(c.path)
	if err != nil {
		return errors.Join(err, c.directory.Close())
	}
	if !os.SameFile(original, current) {
		return errors.Join(errors.New("runner: original cgroup directory was replaced"), c.directory.Close())
	}
	return errors.Join(os.Remove(c.path), c.directory.Close())
}
