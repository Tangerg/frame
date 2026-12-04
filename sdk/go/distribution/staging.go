package distribution

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"

	"github.com/Tangerg/frame/internal/localfile"
	"github.com/Tangerg/frame/sdk/go"
)

type staging struct {
	store    *storeAuthority
	name     string
	identity fs.FileInfo
	root     *os.Root
	limits   Limits
	bytes    int64
}

func (s *storeAuthority) stage() (*staging, error) {
	name := stagingDirectoryPrefix + rand.Text()
	if err := s.root.Mkdir(name, privateDirectoryMode); err != nil {
		return nil, err
	}
	identity, err := s.root.Lstat(name)
	if err != nil {
		return nil, err
	}
	root, err := s.root.OpenRoot(name)
	if err != nil {
		return nil, errors.Join(err, s.root.Remove(name))
	}
	opened, err := root.Stat(".")
	if err != nil || !identity.IsDir() || !os.SameFile(identity, opened) {
		return nil, errors.Join(ErrIntegrity, err, root.Close())
	}
	return &staging{store: s, name: name, identity: identity, root: root, limits: s.limits}, nil
}

func (s *staging) discard() error {
	return errors.Join(s.root.Close(), s.store.removePrivate(s.name, s.identity))
}

// writeFile is used after archive or directory traversal admits the path.
func (s *staging) writeFile(ctx context.Context, name string, mode fs.FileMode, reader io.Reader) (err error) {
	if mode.Type() != 0 || mode&specialFileModes != 0 {
		return frame.ErrInvalid
	}
	if err := s.root.MkdirAll(path.Dir(name), privateDirectoryMode); err != nil {
		return err
	}
	limit := s.limits.MaxExpandedBytes - s.bytes
	if isReleaseMetadata(name) {
		limit = min(limit, s.limits.MaxManifestBytes)
	}
	stagedMode := privateFileMode
	if mode.Perm()&fileExecuteMask != 0 {
		stagedMode |= ownerExecuteBit
	}
	file, err := s.root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, stagedMode)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	size, err := copyBounded(ctx, file, reader, limit)
	if err != nil {
		return err
	}
	if err := flushStaged(file); err != nil {
		return err
	}
	s.bytes += size
	return nil
}

// copyRegular stages the bytes and mode of the file it opened; the release
// digest is computed from exactly those bytes.
func (s *staging) copyRegular(ctx context.Context, input *os.Root, name string, entry fs.DirEntry) error {
	if !entry.Type().IsRegular() {
		return fmt.Errorf("%w: only regular files are accepted", frame.ErrInvalid)
	}
	file, err := localfile.OpenRegularIn(input, name)
	if err != nil {
		return err
	}
	opened, err := file.Stat()
	if err == nil {
		err = s.writeFile(ctx, name, opened.Mode(), file)
	}
	return errors.Join(err, file.Close())
}

func (s *staging) extract(ctx context.Context, archive releaseArchive) error {
	for _, entry := range archive.files {
		if err := withArchiveEntry(entry, func(input io.Reader) error {
			return s.writeFile(ctx, entry.Name, entry.Mode(), input)
		}); err != nil {
			return err
		}
	}
	return nil
}
