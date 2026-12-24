package distribution

import (
	"context"
	"errors"
	"fmt"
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
		return Lease{}, err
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
	if _, err := s.observe(staged.name, staged.identity); err != nil {
		return err
	}
	if err := s.renameRelease(staged.name, destination); err != nil {
		return err
	}
	return sealEntry(staged.root, ".", staged.identity, sealedDirectoryMode)
}

func (s *storeAuthority) resealCached(ctx context.Context, release Release, original fs.FileInfo) (err error) {
	name := release.Digest.String()
	if !modesMatch(original.Mode(), sealedDirectoryMode) && !modesMatch(original.Mode(), privateDirectoryMode) {
		return permissionsChanged(name)
	}
	root, err := s.openDirectory(name, original)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, root.Close()) }()
	if err := sealReleaseContents(ctx, root, release.Manifest, s.limits.MaxEntries); err != nil {
		return err
	}
	if err := sealEntry(root, ".", original, sealedDirectoryMode); err != nil {
		return err
	}
	_, err = s.validateRelease(ctx, root, release.Digest)
	return err
}

func (s *storeAuthority) checkTrust(ctx context.Context, source Source, release Release) error {
	if err := s.trust(ctx, source, release.snapshot()); err != nil {
		return fmt.Errorf("%w: %w", ErrUntrusted, err)
	}
	return nil
}
