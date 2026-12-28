package distribution

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"slices"

	"github.com/Tangerg/frame/internal/localfile"
	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
	"github.com/samber/lo"
)

func (s *storeAuthority) Remove(ctx context.Context, digest framevalue.Digest) error {
	done, err := s.beginOperation(newOperation)
	if err != nil {
		return err
	}
	defer done()
	name, err := releaseName(digest)
	if err != nil {
		return err
	}
	retiring := retiringDirectoryPrefix + rand.Text()
	var withdrawn fs.FileInfo
	err = s.admission.Admit(ctx, func(context.Context) error {
		if err := s.ensureUnused(ctx, digest); err != nil {
			return err
		}
		if err := frame.ContextError(ctx); err != nil {
			return err
		}
		if err := s.admission.RecoveryError(); err != nil {
			return err
		}
		var err error
		withdrawn, err = s.withdraw(name, retiring)
		return err
	})
	if withdrawn != nil {
		err = errors.Join(err, s.removePrivate(retiring, withdrawn))
	}
	return err
}

func (s *storeAuthority) ensureUnused(ctx context.Context, digest framevalue.Digest) error {
	s.mu.Lock()
	leased := s.leases[digest] != 0
	s.mu.Unlock()
	if leased {
		return fmt.Errorf("%w: release %s has an open Lease", framehost.ErrInUse, digest)
	}
	retained, err := s.retained(ctx, digest)
	if err != nil {
		return err
	}
	if retained {
		return fmt.Errorf("%w: the application still needs release %s", framehost.ErrInUse, digest)
	}
	return nil
}

func (s *storeAuthority) withdraw(name, retiring string) (withdrawn fs.FileInfo, err error) {
	info, err := s.root.Lstat(name)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	releaseRoot, err := s.openDirectory(name, info)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, releaseRoot.Close()) }()
	if err := releaseRoot.Chmod(".", privateDirectoryMode); err != nil {
		return nil, err
	}
	if err := s.renameRelease(name, retiring); err != nil {
		restoreErr := releaseRoot.Chmod(".", info.Mode().Perm())
		if errors.Is(err, os.ErrNotExist) {
			err = nil
		}
		return nil, errors.Join(err, restoreErr)
	}
	return info, localfile.SyncDirectory(s.root, ".")
}

// Digests lists the stored releases. Some may be in use; Remove refuses those.
func (s *storeAuthority) Digests(ctx context.Context) (_ []framevalue.Digest, err error) {
	done, err := s.beginOperation(newOperation)
	if err != nil {
		return nil, err
	}
	defer done()
	directory, err := s.root.Open(".")
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, directory.Close()) }()
	var result []framevalue.Digest
	for {
		if err := frame.ContextError(ctx); err != nil {
			return nil, err
		}
		entries, readErr := directory.ReadDir(directoryReadBatch)
		result = append(result, lo.FilterMap(entries, func(entry os.DirEntry, _ int) (framevalue.Digest, bool) {
			digest, err := framevalue.ParseDigest(entry.Name())
			return digest, err == nil
		})...)
		if errors.Is(readErr, io.EOF) {
			slices.SortFunc(result, framevalue.Digest.Compare)
			return result, nil
		}
		if readErr != nil {
			return nil, readErr
		}
	}
}
