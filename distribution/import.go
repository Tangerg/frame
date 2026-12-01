package distribution

import (
	"context"
	"errors"
	"io/fs"
	"os"

	"github.com/Tangerg/frame/internal/localfile"
	"github.com/Tangerg/frame/value"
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
	input, err := os.OpenRoot(directory)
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
	err = staged.paths.walk(ctx, input, staged.limits.MaxEntries, func(name string, entry fs.DirEntry) error {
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
	data, digest, err := captureArchive(ctx, fileName, s.limits.MaxArchiveBytes, expected)
	if err != nil {
		return Lease{}, err
	}
	archive, err := s.limits.openArchive(data)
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
	return s.publishHeld(ctx, staged, Source{Location: fileName, ArchiveDigest: digest}, inspect)
}

func captureArchive(ctx context.Context, fileName string, limit int64, expected *value.Digest) (_ []byte, _ value.Digest, err error) {
	var pin value.Digest
	if expected != nil {
		pin = *expected
		if pin.Validate() != nil {
			return nil, value.Digest{}, ErrInvalid
		}
	}
	file, err := localfile.OpenRegular(fileName)
	if err != nil {
		return nil, value.Digest{}, err
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	info, err := file.Stat()
	if err != nil {
		return nil, value.Digest{}, err
	}
	if info.Size() > limit {
		return nil, value.Digest{}, ErrCapacity
	}
	data, err := readBounded(ctx, file, limit)
	if err != nil {
		return nil, value.Digest{}, err
	}
	digest := value.Hash(data)
	if expected != nil && digest != pin {
		return nil, value.Digest{}, ErrIntegrity
	}
	return data, digest, nil
}
