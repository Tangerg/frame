package distribution

import (
	"archive/zip"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"runtime"
	"strings"

	"github.com/Tangerg/frame/internal/localfile"
)

type staging struct {
	stagedFiles
	store    *storeAuthority
	name     string
	identity fs.FileInfo
}

type stagedFiles struct {
	root   *os.Root
	limits Limits
	paths  pathInventory
	bytes  int64
}

func newStagedFiles(root *os.Root, limits Limits) stagedFiles {
	return stagedFiles{root: root, limits: limits, paths: pathInventory{}}
}

func (s *storeAuthority) stage() (*staging, error) {
	name, root, identity, err := s.privateDirectory(stagingDirectoryPrefix)
	if err != nil {
		return nil, err
	}
	return &staging{store: s, name: name, identity: identity, stagedFiles: newStagedFiles(root, s.limits)}, nil
}

func (s *staging) discard() error {
	return errors.Join(s.root.Close(), s.store.removePrivate(s.name, s.identity))
}

func (s *stagedFiles) writeFile(ctx context.Context, name string, mode fs.FileMode, reader io.Reader) error {
	if !s.paths.ownsFile(name) {
		return fmt.Errorf("%w: file path has not been admitted", ErrInvalid)
	}
	if mode.Type() != 0 || mode&specialFileModes != 0 {
		return ErrInvalid
	}
	if err := s.root.MkdirAll(path.Dir(name), privateDirectoryMode); err != nil {
		return err
	}
	limit := s.limits.MaxExpandedBytes - s.bytes
	if isReleaseMetadata(name) {
		limit = min(limit, s.limits.MaxManifestBytes)
	}
	data, err := readBounded(ctx, reader, limit)
	if err != nil {
		return err
	}
	s.bytes += int64(len(data))
	stagedMode := privateFileMode
	if mode.Perm()&fileExecuteMask != 0 {
		stagedMode |= ownerExecuteBit
	}
	file, err := s.root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, stagedMode)
	if err != nil {
		return err
	}
	_, writeErr := file.Write(data)
	if writeErr == nil && runtime.GOOS == "windows" {
		writeErr = file.Sync()
	}
	return errors.Join(writeErr, file.Close())
}

// Source paths can change during staging; the copied file must retain its
// original identity, size and modification time through the read.
func (s *stagedFiles) copyRegular(ctx context.Context, input *os.Root, name string, entry fs.DirEntry) error {
	info, err := entry.Info()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%w: only regular files are accepted", ErrInvalid)
	}
	file, err := localfile.OpenRegularIn(input, name)
	if err != nil {
		return err
	}
	opened, err := file.Stat()
	if err != nil {
		return errors.Join(err, file.Close())
	}
	if !os.SameFile(info, opened) || !opened.Mode().IsRegular() {
		return errors.Join(ErrIntegrity, file.Close())
	}
	copyErr := s.writeFile(ctx, name, opened.Mode(), file)
	after, statErr := file.Stat()
	if statErr == nil && (!os.SameFile(opened, after) || opened.Size() != after.Size() || !opened.ModTime().Equal(after.ModTime())) {
		statErr = ErrIntegrity
	}
	return errors.Join(copyErr, statErr, file.Close())
}

func (s *stagedFiles) extract(ctx context.Context, archive *zip.Reader) error {
	for _, entry := range archive.File {
		name := strings.TrimSuffix(entry.Name, "/")
		if entry.Mode().Type() != 0 && entry.Mode().Type() != fs.ModeDir {
			return ErrInvalid
		}
		kind := fileEntry
		if entry.Mode().IsDir() {
			kind = directoryEntry
		}
		if err := s.paths.admitBounded(name, kind, s.limits.MaxEntries); err != nil {
			return err
		}
		if kind == directoryEntry {
			continue
		}
		if !s.limits.admitsExpansion(entry.UncompressedSize64, entry.CompressedSize64) {
			return ErrCapacity
		}
		input, err := entry.Open()
		if err != nil {
			return err
		}
		if err := errors.Join(s.writeFile(ctx, name, entry.Mode(), input), input.Close()); err != nil {
			return err
		}
	}
	return nil
}
