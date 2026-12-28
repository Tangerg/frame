package runner

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/Tangerg/frame/internal/boundedio"
	"github.com/Tangerg/frame/internal/localfile"
	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

const (
	executableSnapshotMode   os.FileMode = 0o500
	executableSnapshotPrefix             = "executable-"
)

func (s *Server) snapshotExecutable(request LaunchRequest) (_ string, err error) {
	input, info, err := localfile.OpenRegular(request.Command)
	if err != nil {
		return "", err
	}
	defer input.Close()
	if info.Size() > s.config.MaxExecutableBytes {
		return "", fmt.Errorf("%w: %s has %d bytes; the limit is %d", frame.ErrCapacity, request.Command, info.Size(), s.config.MaxExecutableBytes)
	}
	directory := executableSnapshotPrefix + rand.Text()
	if err := s.directory.Mkdir(directory, localfile.PrivateDirectoryMode); err != nil {
		return "", err
	}
	// A multi-call program may select its operation by its own file name.
	path := filepath.Join(directory, executableName(filepath.Base(request.Command)))
	file, err := s.directory.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, localfile.PrivateFileMode)
	if err != nil {
		return "", errors.Join(err, s.directory.Remove(directory))
	}
	defer func() {
		if err == nil {
			err = closeExecutable(s.directory, path, file)
		} else {
			err = errors.Join(err, file.Close())
		}
		if err != nil {
			err = errors.Join(err, s.releaseExecutable(path))
		}
	}()
	digest := framevalue.NewDigester()
	if _, err := boundedio.Copy(io.MultiWriter(file, digest), input, s.config.MaxExecutableBytes); err != nil {
		return "", err
	}
	if actual := digest.Digest(); actual != request.ExecutableDigest {
		return "", fmt.Errorf("%s has the digest %s, not the approved digest %s", request.Command, actual, request.ExecutableDigest)
	}
	if err := file.Chmod(executableSnapshotMode); err != nil {
		return "", err
	}
	if err := file.Sync(); err != nil {
		return "", err
	}
	return path, nil
}

func (s *Server) releaseExecutable(path string) error {
	if err := errors.Join(s.directory.Remove(path), s.directory.Remove(filepath.Dir(path))); err != nil {
		return fmt.Errorf("runner: remove the copy of the executable: %w", err)
	}
	return nil
}
