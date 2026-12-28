package distribution

import (
	"archive/zip"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"slices"

	framevalue "github.com/Tangerg/frame/sdk/go/value"
	"github.com/samber/lo"
)

type VerifiedArchive struct {
	ArchiveDigest framevalue.Digest
	Release       Release
}

// VerifyArchive refuses an archive that does not match expected, unless
// expected is nil. It neither stores the release nor asks Trust.
func VerifyArchive(ctx context.Context, name string, expected *framevalue.Digest, limits Limits) (VerifiedArchive, error) {
	limits, err := limits.resolve()
	if err != nil {
		return VerifiedArchive{}, err
	}
	archive, err := readArchive(ctx, name, expected, limits)
	if err != nil {
		return VerifiedArchive{}, err
	}
	release, err := archive.verify(ctx)
	if err != nil {
		return VerifiedArchive{}, err
	}
	return VerifiedArchive{ArchiveDigest: archive.digest, Release: release}, nil
}

func (a releaseArchive) verify(ctx context.Context) (Release, error) {
	var release Release
	if err := openEntry(a.manifest, func(input io.Reader) error {
		size := a.manifest.FileInfo().Size()
		manifest, err := readBounded(ctx, input, size, size)
		if err != nil {
			return err
		}
		release, err = parseRelease(manifest)
		return err
	}); err != nil {
		return Release{}, err
	}
	artifacts := expectArtifacts(release.Manifest)
	for _, entry := range a.files {
		if entry == a.manifest {
			continue
		}
		artifact, err := artifacts.take(entry.Name)
		if err != nil {
			return Release{}, err
		}
		if err := artifact.checkInfo(entry.FileInfo(), unsealedTree); err != nil {
			return Release{}, err
		}
		if err := openEntry(entry, func(input io.Reader) error { return artifact.checkContent(ctx, input) }); err != nil {
			return Release{}, err
		}
	}
	return release, artifacts.complete()
}

func openEntry(entry *zip.File, use func(io.Reader) error) error {
	input, err := entry.Open()
	if err != nil {
		return err
	}
	return errors.Join(use(input), input.Close())
}

func (s *storeAuthority) Inspect(ctx context.Context, digest framevalue.Digest) (Release, error) {
	done, err := s.beginOperation(newOperation)
	if err != nil {
		return Release{}, err
	}
	defer done()
	return s.inspect(ctx, digest)
}

func (s *storeAuthority) inspect(ctx context.Context, digest framevalue.Digest) (Release, error) {
	root, err := s.openRelease(digest)
	if err != nil {
		return Release{}, err
	}
	defer root.Close()
	return s.validateRelease(ctx, root, digest)
}

func (s *storeAuthority) validateRelease(ctx context.Context, root *os.Root, digest framevalue.Digest) (Release, error) {
	release, err := validateTree(ctx, root, s.limits, sealedTree)
	if err != nil {
		return Release{}, err
	}
	if release.Digest != digest {
		return Release{}, fmt.Errorf("%w: the directory of release %s has the manifest of release %s", ErrIntegrity, digest, release.Digest)
	}
	return release, nil
}

func validateTree(ctx context.Context, root *os.Root, limits Limits, admission treeAdmission) (Release, error) {
	release, err := readReleaseMetadata(ctx, root, limits)
	if err != nil {
		return Release{}, err
	}
	artifacts, budget := expectArtifacts(release.Manifest), budget{limits: limits}
	if err := (pathInventory{}).walk(ctx, root, limits.MaxEntries, func(name string, entry fs.DirEntry) error {
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if info.IsDir() {
			return admission.checkMode(name, info.Mode(), sealedDirectoryMode)
		}
		if err := admitFile(name, info.Mode()); err != nil {
			return err
		}
		if err := budget.admit(name, uint64(info.Size())); err != nil {
			return err
		}
		if isReleaseMetadata(name) {
			return admission.checkMode(name, info.Mode(), sealedFileMode)
		}
		artifact, err := artifacts.take(name)
		if err != nil {
			return err
		}
		return artifact.openStored(root, admission, func(input io.Reader) error { return artifact.checkContent(ctx, input) })
	}); err != nil {
		return Release{}, err
	}
	return release, artifacts.complete()
}

func readReleaseMetadata(ctx context.Context, root *os.Root, limits Limits) (_ Release, err error) {
	file, info, err := openStored(root, ManifestName)
	if err != nil {
		return Release{}, err
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	budget := budget{limits: limits}
	if err := budget.admit(ManifestName, uint64(info.Size())); err != nil {
		return Release{}, err
	}
	manifest, err := readBounded(ctx, file, info.Size(), info.Size())
	if err != nil {
		return Release{}, err
	}
	return parseRelease(manifest)
}

func openStored(root *os.Root, name string) (*os.File, fs.FileInfo, error) {
	file, info, err := openArtifact(root, name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil, fmt.Errorf("%w: %w", ErrIntegrity, err)
	}
	return file, info, err
}

type artifactInventory map[string]Artifact

func expectArtifacts(manifest Manifest) artifactInventory {
	return lo.KeyBy(manifest.Artifacts, func(artifact Artifact) string { return artifact.Path })
}

func (expected artifactInventory) take(name string) (Artifact, error) {
	artifact, listed := expected[name]
	if !listed {
		return Artifact{}, fmt.Errorf("%w: the manifest does not list the file %q", ErrIntegrity, name)
	}
	delete(expected, name)
	return artifact, nil
}

func (expected artifactInventory) complete() error {
	if len(expected) != 0 {
		return fmt.Errorf("%w: the manifest lists the file %q, which is missing", ErrIntegrity, slices.Min(slices.Collect(maps.Keys(expected))))
	}
	return nil
}

func (a Artifact) openStored(root *os.Root, admission treeAdmission, use func(io.Reader) error) error {
	file, info, err := openStored(root, a.Path)
	if err != nil {
		return err
	}
	if err = a.checkInfo(info, admission); err == nil {
		err = use(file)
	}
	return errors.Join(err, file.Close())
}

func (a Artifact) checkInfo(info fs.FileInfo, admission treeAdmission) error {
	if err := admission.checkMode(a.Path, info.Mode(), a.fileMode(sealedTree)); err != nil {
		return err
	}
	if enforcesExecutableBit && (info.Mode().Perm()&fileExecuteMask != 0) != a.Executable {
		return fmt.Errorf("%w: the file %q and the manifest disagree on whether it is executable", ErrIntegrity, a.Path)
	}
	if info.Size() != a.Size {
		return fmt.Errorf("%w: the file %q has %d bytes, but the manifest says %d", ErrIntegrity, a.Path, info.Size(), a.Size)
	}
	return nil
}

func (a Artifact) checkContent(ctx context.Context, input io.Reader) error {
	digest := framevalue.NewDigester()
	if _, err := copyBounded(ctx, digest, input, a.Size); err != nil {
		return err
	}
	if digest.Digest() != a.Digest {
		return fmt.Errorf("%w: the content of the file %q does not have the digest of the manifest", ErrIntegrity, a.Path)
	}
	return nil
}
