package distribution

import (
	"context"
	"crypto/rand"
	"errors"
	"io"
	"io/fs"
	"os"
	"slices"

	"github.com/Tangerg/frame/internal/localfile"
	"github.com/Tangerg/frame/sdk/go"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	"github.com/Tangerg/frame/sdk/go/value"
	"github.com/samber/lo"
)

func (s *storeAuthority) Remove(ctx context.Context, digest value.Digest) error {
	done, err := s.beginOperation(newOperation)
	if err != nil {
		return err
	}
	defer done()
	if digest.Validate() != nil {
		return frame.ErrInvalid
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
		withdrawn, err = s.withdraw(digest, retiring)
		return err
	})
	if withdrawn != nil {
		// Only the tree moved by this operation may be deleted after admission.
		err = errors.Join(err, s.removePrivate(retiring, withdrawn))
	}
	return err
}

func (s *storeAuthority) ensureUnused(ctx context.Context, digest value.Digest) error {
	s.mu.Lock()
	leased := s.leases[digest] != 0
	s.mu.Unlock()
	if leased {
		return framehost.ErrInUse
	}
	retained, err := s.retained(ctx, digest)
	if err != nil {
		return err
	}
	if retained {
		return framehost.ErrInUse
	}
	return nil
}

// A successful rename transfers the original directory identity to the caller,
// even if the following namespace sync fails.
func (s *storeAuthority) withdraw(digest value.Digest, retiring string) (withdrawn fs.FileInfo, err error) {
	name := digest.String()
	info, err := s.root.Lstat(name)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.IsDir() || info.Mode()&fs.ModeSymlink != 0 {
		return nil, ErrIntegrity
	}
	releaseRoot, err := s.root.OpenRoot(name)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, releaseRoot.Close()) }()
	opened, err := releaseRoot.Stat(".")
	if err != nil || !os.SameFile(info, opened) {
		return nil, errors.Join(ErrIntegrity, err)
	}
	// The Store lock excludes other authorities, and admission serializes names
	// created by this one. A pre-existing private tree belongs to its own removal.
	if _, err := s.root.Lstat(retiring); err == nil {
		return nil, &fs.PathError{Op: "withdraw", Path: retiring, Err: fs.ErrExist}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	// Older macOS filesystems require the renamed directory to be writable.
	// Admission has excluded leases and retention; its contents stay sealed.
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

// Digests observes the content namespace. Each later Remove still checks the
// original retention facts and live claims under the shared admission gate.
func (s *storeAuthority) Digests(ctx context.Context) (_ []value.Digest, err error) {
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
	var result []value.Digest
	for {
		if err := frame.ContextError(ctx); err != nil {
			return nil, err
		}
		entries, readErr := directory.ReadDir(directoryReadBatch)
		result = append(result, lo.FilterMap(entries, func(entry os.DirEntry, _ int) (value.Digest, bool) {
			digest, err := value.ParseDigest(entry.Name())
			return digest, err == nil
		})...)
		if errors.Is(readErr, io.EOF) {
			slices.SortFunc(result, value.Digest.Compare)
			return result, nil
		}
		if readErr != nil {
			return nil, readErr
		}
	}
}
