package distribution

import (
	"context"
	"errors"
	"io/fs"

	"github.com/Tangerg/frame/internal/localfile"
	"github.com/Tangerg/frame/sdk/go/value"
)

// Inspect checks a verified staging tree before publication. The read-only files
// are valid for this call. A refusal leaves the store and its leases untouched.
type Inspect func(context.Context, Release, fs.FS) error

// ImportDirectory publishes a release from a source directory and returns the
// lease that holds it; the caller closes that lease.
func (s *storeAuthority) ImportDirectory(ctx context.Context, directory string, inspect Inspect) (lease Lease, err error) {
	done, err := s.beginOperation(newOperation)
	if err != nil {
		return Lease{}, err
	}
	defer done()
	input, err := localfile.OpenRoot(directory)
	if err != nil {
		return Lease{}, err
	}
	defer func() {
		err = errors.Join(err, input.Close())
		if err != nil && lease.Valid() {
			err = errors.Join(err, lease.Close())
			lease = Lease{}
		}
	}()
	staged, err := s.stage()
	if err != nil {
		return Lease{}, err
	}
	defer func() { err = errors.Join(err, staged.discard()) }()
	paths := pathInventory{}
	err = paths.walk(ctx, input, staged.limits.MaxEntries, func(name string, entry fs.DirEntry) error {
		if entry.IsDir() {
			return nil
		}
		return staged.copyRegular(ctx, input, name, entry)
	})
	if err != nil {
		return Lease{}, err
	}
	return s.publishHeld(ctx, staged, Source{Location: directory}, inspect)
}

// Networking and trust policy belong to the application. This operation keeps
// the digest-pinned archive and its installed content under one original lease.
// ImportArchive checks the expected digest when supplied. A locally selected
// archive without an external pin still records the captured digest on its lease.
func (s *storeAuthority) ImportArchive(ctx context.Context, fileName string, expected *value.Digest, inspect Inspect) (lease Lease, err error) {
	done, err := s.beginOperation(newOperation)
	if err != nil {
		return Lease{}, err
	}
	defer done()
	archive, err := readArchive(ctx, fileName, expected, s.limits)
	if err != nil {
		return Lease{}, err
	}
	staged, err := s.stage()
	if err != nil {
		return Lease{}, err
	}
	defer func() {
		err = errors.Join(err, staged.discard())
		if err != nil && lease.Valid() {
			err = errors.Join(err, lease.Close())
			lease = Lease{}
		}
	}()
	if err := staged.extract(ctx, archive); err != nil {
		return Lease{}, err
	}
	return s.publishHeld(ctx, staged, Source{Location: fileName, ArchiveDigest: archive.digest}, inspect)
}
