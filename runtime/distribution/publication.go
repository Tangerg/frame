package distribution

import (
	"context"
	"errors"
	"io/fs"
	"os"

	"github.com/Tangerg/frame/internal/localfile"
)

func (s *storeAuthority) publishHeld(ctx context.Context, staged *staging, source Source, inspect Inspect) (Lease, error) {
	release, err := validateTree(ctx, staged.root, s.limits, unsealedTree)
	if err != nil {
		return Lease{}, err
	}
	if err := s.checkTrust(ctx, source, release); err != nil {
		return Lease{}, errors.Join(ErrUntrusted, err)
	}
	if inspect != nil {
		if err := inspect(ctx, release.snapshot(), staged.root.FS()); err != nil {
			return Lease{}, err
		}
	}
	if err := sealReleaseContents(ctx, staged.root, release.Manifest, s.limits.MaxEntries); err != nil {
		return Lease{}, err
	}
	var lease Lease
	err = s.admission.Admit(ctx, func(context.Context) error {
		destination := release.Digest.String()
		info, err := s.root.Lstat(destination)
		switch {
		case err == nil:
			err = s.resealCached(ctx, release, info)
		case errors.Is(err, os.ErrNotExist):
			err = s.publishStaged(staged, destination)
		}
		if err != nil {
			return err
		}
		if err := localfile.SyncDirectory(s.root, "."); err != nil {
			return err
		}
		lease = s.claimRelease(release, &source)
		return nil
	})
	return lease, err
}

func (s *storeAuthority) publishStaged(staged *staging, destination string) error {
	info, err := s.root.Lstat(staged.name)
	if err != nil || !os.SameFile(staged.identity, info) {
		return errors.Join(ErrIntegrity, err)
	}
	if err := s.renameRelease(staged.name, destination); err != nil {
		return err
	}
	return sealEntry(staged.root, ".", staged.identity, sealedDirectoryMode)
}

func (s *storeAuthority) resealCached(ctx context.Context, release Release, original fs.FileInfo) (err error) {
	if original.Mode()&specialFileModes != 0 || !modesMatch(original.Mode(), sealedDirectoryMode) && !modesMatch(original.Mode(), privateDirectoryMode) {
		return ErrIntegrity
	}
	root, err := s.openDirectory(release.Digest.String(), original)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, root.Close()) }()
	if err := sealReleaseContents(ctx, root, release.Manifest, s.limits.MaxEntries); err != nil {
		return errors.Join(ErrIntegrity, err)
	}
	if err := sealEntry(root, ".", original, sealedDirectoryMode); err != nil {
		return err
	}
	verified, err := validateTree(ctx, root, s.limits, sealedTree)
	if err != nil || verified.Digest != release.Digest {
		return errors.Join(ErrIntegrity, err)
	}
	return nil
}

func (s *storeAuthority) checkTrust(ctx context.Context, source Source, release Release) error {
	return s.trust(ctx, source, release.snapshot())
}
