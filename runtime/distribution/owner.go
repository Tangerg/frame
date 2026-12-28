package distribution

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/Tangerg/frame/internal/localfile"
	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

const (
	directoryReadBatch      = 256
	stagingDirectoryPrefix  = ".stage-"
	retiringDirectoryPrefix = ".retiring-"
)

func (s *storeAuthority) openOwner() (err error) {
	s.root, err = localfile.OpenRoot(s.directory)
	if err != nil {
		return err
	}
	defer func() {
		if err == nil {
			return
		}
		if s.lock != nil {
			err = errors.Join(err, s.lock.Close())
		}
		err = errors.Join(err, s.root.Close())
	}()
	s.identity, err = s.root.Stat(".")
	if err != nil {
		return err
	}
	s.lock, err = localfile.LockDirectory(s.root)
	if errors.Is(err, localfile.ErrLocked) {
		return fmt.Errorf("%w: %w", framehost.ErrInUse, err)
	}
	if err != nil {
		return err
	}
	if err := s.validateDirectory(); err != nil {
		return err
	}
	if err := s.reclaimPrivate(); err != nil {
		return err
	}
	return localfile.SyncDirectory(s.root, ".")
}

func (s *storeAuthority) reclaimPrivate() (err error) {
	directory, err := s.root.Open(".")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, directory.Close()) }()
	for {
		entries, readErr := directory.ReadDir(directoryReadBatch)
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			return readErr
		}
		for _, entry := range entries {
			if !strings.HasPrefix(entry.Name(), stagingDirectoryPrefix) && !strings.HasPrefix(entry.Name(), retiringDirectoryPrefix) {
				continue
			}
			info, err := s.root.Lstat(entry.Name())
			if err != nil {
				return err
			}
			if err := s.removePrivate(entry.Name(), info); err != nil {
				return err
			}
		}
		if errors.Is(readErr, io.EOF) {
			return nil
		}
	}
}

func (s *storeAuthority) validateDirectory() error {
	info, err := os.Lstat(s.directory)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrIntegrity, err)
	}
	canonical, err := filepath.EvalSymlinks(s.directory)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrIntegrity, err)
	}
	if !os.SameFile(s.identity, info) || canonical != s.directory {
		return replaced(s.directory)
	}
	return nil
}

type storePhase uint8

const (
	storeOpen storePhase = iota
	storeDraining
	storeReleasing
)

type ioOrigin uint8

const (
	newOperation ioOrigin = iota
	leaseOperation
)

func (s *storeAuthority) beginOperation(origin ioOrigin) (func(), error) {
	if s == nil {
		return nil, fmt.Errorf("%w: the Store was not opened", frame.ErrInvalid)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.phase == storeReleasing || s.phase == storeDraining && origin == newOperation {
		return nil, fmt.Errorf("%w: the Store in %s", frame.ErrClosed, s.directory)
	}
	if err := s.validateDirectory(); err != nil {
		return nil, err
	}
	s.operations++
	return func() {
		s.mu.Lock()
		s.operations--
		s.releaseIfDrainedLocked()
		s.mu.Unlock()
	}, nil
}

// Close refuses new work and waits until every Lease is closed. It goes on
// after ctx ends.
func (s *storeAuthority) Close(ctx context.Context) error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	if s.phase == storeOpen {
		s.phase = storeDraining
		s.releaseIfDrainedLocked()
	}
	s.mu.Unlock()
	_, err := s.released.Wait(ctx)
	return err
}

func (s *storeAuthority) releaseIfDrainedLocked() {
	if s.phase != storeDraining || s.operations != 0 || len(s.leases) != 0 {
		return
	}
	s.phase = storeReleasing
	go func() {
		err := s.root.Close()
		if err == nil {
			err = s.lock.Close()
		}
		s.released.Complete(struct{}{}, err)
	}()
}

// Without the check, a zero digest names the directory of the Store.
func releaseName(digest framevalue.Digest) (string, error) {
	if err := digest.Validate(); err != nil {
		return "", fmt.Errorf("%w: a stored release has a digest: %w", frame.ErrInvalid, err)
	}
	return digest.String(), nil
}

func (s *storeAuthority) openRelease(digest framevalue.Digest) (*os.Root, error) {
	name, err := releaseName(digest)
	if err != nil {
		return nil, err
	}
	info, err := s.root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if err := sealedTree.checkMode(name, info.Mode(), sealedDirectoryMode); err != nil {
		return nil, err
	}
	return s.openDirectory(name, info)
}

// OpenRoot opens only inner path elements as directories. Without the final
// dot it would wait for the writer of a FIFO.
func (s *storeAuthority) openDirectory(name string, expected fs.FileInfo) (*os.Root, error) {
	if !expected.IsDir() {
		return nil, fmt.Errorf("%w: %q is not a directory", ErrIntegrity, name)
	}
	root, err := s.root.OpenRoot(name + "/.")
	if err != nil {
		return nil, err
	}
	opened, err := root.Stat(".")
	if err == nil && !unchanged(expected, opened) {
		err = replaced(name)
	}
	if err != nil {
		return nil, errors.Join(err, root.Close())
	}
	return root, nil
}

// observe reads the state of a directory again, unless something has replaced
// it.
func (s *storeAuthority) observe(name string, original fs.FileInfo) (fs.FileInfo, error) {
	info, err := s.root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !os.SameFile(original, info) {
		return nil, replaced(name)
	}
	return info, nil
}

func (s *storeAuthority) removePrivate(name string, original fs.FileInfo) error {
	info, err := s.observe(name, original)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	root, err := s.openDirectory(name, info)
	if err != nil {
		return err
	}
	err = fs.WalkDir(root.FS(), ".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return root.Chmod(path, privateDirectoryMode)
		}
		return nil
	})
	err = errors.Join(err, root.Close())
	if err != nil {
		return err
	}
	if _, err := s.observe(name, original); err != nil {
		return err
	}
	return s.root.RemoveAll(name)
}
