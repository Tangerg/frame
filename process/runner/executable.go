package runner

import (
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/Tangerg/frame/internal/boundedio"
	"github.com/Tangerg/frame/internal/localfile"
	framevalue "github.com/Tangerg/frame/value"
)

const (
	executableSnapshotMode   os.FileMode = 0500
	executableSnapshotPrefix             = "executable-"
)

func (s *Server) snapshotExecutable(request LaunchRequest) (_ string, err error) {
	input, err := localfile.OpenRegular(request.Command)
	if err != nil {
		return "", err
	}
	defer input.Close()
	info, err := input.Stat()
	if err != nil {
		return "", err
	}
	if info.Size() > s.config.MaxExecutableBytes {
		return "", errors.New("runner: invalid executable")
	}
	directory := executableSnapshotPrefix + rand.Text()
	if err := s.directory.Mkdir(directory, localfile.PrivateDirectoryMode); err != nil {
		return "", err
	}
	// Some multi-call programs select their operation from the executable on disk.
	path := filepath.Join(directory, executableName(filepath.Base(request.Command)))
	file, err := s.directory.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, localfile.PrivateFileMode)
	if err != nil {
		return "", errors.Join(err, s.directory.Remove(directory))
	}
	defer func() {
		err = errors.Join(err, file.Close())
		if err != nil {
			err = errors.Join(err, s.releaseExecutable(path))
		}
	}()
	hash := sha256.New()
	if _, err := boundedio.Copy(io.MultiWriter(file, hash), input, s.config.MaxExecutableBytes); err != nil {
		return "", err
	}
	if framevalue.DigestOf([sha256.Size]byte(hash.Sum(nil))) != request.ExecutableDigest {
		return "", errors.New("runner: executable digest mismatch")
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
		return fmt.Errorf("runner: executable snapshot cleanup failed: %w", err)
	}
	return nil
}
