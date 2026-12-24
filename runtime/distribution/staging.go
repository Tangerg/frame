package distribution

import (
	"context"
	"crypto/rand"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
)

type staging struct {
	store    *storeAuthority
	name     string
	identity fs.FileInfo
	root     *os.Root
}

func (s *storeAuthority) stage() (_ *staging, err error) {
	name := stagingDirectoryPrefix + rand.Text()
	if err := s.root.Mkdir(name, privateDirectoryMode); err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, s.root.Remove(name))
		}
	}()
	identity, err := s.root.Lstat(name)
	if err != nil {
		return nil, err
	}
	root, err := s.openDirectory(name, identity)
	if err != nil {
		return nil, err
	}
	return &staging{store: s, name: name, identity: identity, root: root}, nil
}

func (s *staging) discard() error {
	return errors.Join(s.root.Close(), s.store.removePrivate(s.name, s.identity))
}

func (s *staging) writeFile(ctx context.Context, name string, info fs.FileInfo, reader io.Reader) (err error) {
	if err := s.root.MkdirAll(path.Dir(name), privateDirectoryMode); err != nil {
		return err
	}
	mode := privateFileMode
	if info.Mode().Perm()&fileExecuteMask != 0 {
		mode |= ownerExecuteBit
	}
	file, err := s.root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	if _, err := copyBounded(ctx, file, reader, info.Size()); err != nil {
		return err
	}
	return flushStaged(file)
}

func (s *staging) copyDirectory(ctx context.Context, input *os.Root) error {
	limits := s.store.limits
	budget := budget{limits: limits}
	return pathInventory{}.walk(ctx, input, limits.MaxEntries, func(name string, entry fs.DirEntry) (err error) {
		if entry.IsDir() {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if err := admitFile(name, info.Mode()); err != nil {
			return err
		}
		file, opened, err := openObserved(input, name, info)
		if err != nil {
			return err
		}
		defer func() { err = errors.Join(err, file.Close()) }()
		if err := budget.admit(name, uint64(opened.Size())); err != nil {
			return err
		}
		return s.writeFile(ctx, name, opened, file)
	})
}

func (s *staging) extract(ctx context.Context, archive releaseArchive) error {
	for _, entry := range archive.files {
		input, err := entry.Open()
		if err != nil {
			return err
		}
		if err := errors.Join(s.writeFile(ctx, entry.Name, entry.FileInfo(), input), input.Close()); err != nil {
			return err
		}
	}
	return nil
}
