package distribution

import (
	"context"
	"errors"
	"io/fs"
	"os"

	"github.com/Tangerg/frame/value"
)

type VerifiedArchive struct {
	ArchiveDigest value.Digest
	Release       Release
}

// VerifyArchive derives the digest and release from one bounded capture. An
// expected digest pins that capture before extraction; trust belongs to the
// application consuming the verified result.
func VerifyArchive(ctx context.Context, archive string, expected *value.Digest, limits Limits) (_ VerifiedArchive, err error) {
	limits, err = limits.resolve()
	if err != nil {
		return VerifiedArchive{}, err
	}
	var pin value.Digest
	if expected != nil {
		pin = *expected
		if pin.Validate() != nil {
			return VerifiedArchive{}, ErrInvalid
		}
	}
	data, digest, err := captureArchive(ctx, archive, limits.MaxArchiveBytes)
	if err != nil {
		return VerifiedArchive{}, err
	}
	if expected != nil && digest != pin {
		return VerifiedArchive{}, ErrIntegrity
	}
	reader, err := limits.openArchive(data)
	if err != nil {
		return VerifiedArchive{}, err
	}
	directory, err := os.MkdirTemp("", "frame-verify-")
	if err != nil {
		return VerifiedArchive{}, err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(directory)) }()
	root, err := os.OpenRoot(directory)
	if err != nil {
		return VerifiedArchive{}, err
	}
	defer func() { err = errors.Join(err, root.Close()) }()
	tree := newStagedFiles(root, limits)
	if err := tree.extract(ctx, reader); err != nil {
		return VerifiedArchive{}, err
	}
	release, err := validateTree(ctx, root, limits, unsealedTree)
	if err != nil {
		return VerifiedArchive{}, err
	}
	return VerifiedArchive{ArchiveDigest: digest, Release: release}, nil
}

func (s *storeAuthority) Inspect(ctx context.Context, digest value.Digest) (Release, error) {
	done, err := s.beginOperation(newOperation)
	if err != nil {
		return Release{}, err
	}
	defer done()
	return s.inspect(ctx, digest)
}

func (s *storeAuthority) inspect(ctx context.Context, digest value.Digest) (Release, error) {
	if digest.Validate() != nil {
		return Release{}, ErrInvalid
	}
	root, err := s.openRelease(digest)
	if err != nil {
		return Release{}, err
	}
	defer root.Close()
	release, err := validateTree(ctx, root, s.limits, sealedTree)
	if err != nil {
		return Release{}, err
	}
	if release.Digest != digest {
		return Release{}, ErrIntegrity
	}
	return release, nil
}

func validateTree(ctx context.Context, root *os.Root, limits Limits, admission treeAdmission) (Release, error) {
	release, err := readReleaseMetadata(ctx, root, limits.MaxManifestBytes)
	if err != nil {
		return Release{}, err
	}
	verifier := artifactVerifier{ctx: ctx, root: root, admission: admission, limits: limits, expected: make(map[string]Artifact, len(release.Manifest.Artifacts))}
	for _, artifact := range release.Manifest.Artifacts {
		verifier.expected[artifact.Path] = artifact
	}
	paths := pathInventory{}
	if err := paths.walk(ctx, root, limits.MaxEntries, verifier.visit); err != nil {
		return Release{}, err
	}
	if len(verifier.expected) != 0 {
		return Release{}, ErrIntegrity
	}
	return release, nil
}

func readReleaseMetadata(ctx context.Context, root *os.Root, limit int64) (Release, error) {
	manifestFile, err := readRegular(ctx, root, ManifestName, limit)
	if err != nil {
		return Release{}, err
	}
	manifest, err := ParseManifest(manifestFile.data)
	if err != nil {
		return Release{}, err
	}
	digest, err := manifest.Identity()
	if err != nil {
		return Release{}, err
	}
	return Release{Digest: digest, Manifest: manifest}, nil
}

type artifactVerifier struct {
	admission treeAdmission
	ctx       context.Context
	root      *os.Root
	limits    Limits
	expected  map[string]Artifact
	size      int64
}

func (v *artifactVerifier) visit(name string, entry fs.DirEntry) error {
	info, err := entry.Info()
	if err != nil {
		return err
	}
	if info.Mode()&specialFileModes != 0 {
		return ErrInvalid
	}
	if info.IsDir() {
		if v.admission == sealedTree && info.Mode().Perm() != sealedDirectoryMode {
			return ErrIntegrity
		}
		return nil
	}
	if err := v.account(info); err != nil {
		return err
	}
	if isReleaseMetadata(name) {
		if v.admission == sealedTree && info.Mode().Perm() != sealedFileMode {
			return ErrIntegrity
		}
		return nil
	}
	artifact, ok := v.expected[name]
	if !ok {
		return ErrIntegrity
	}
	content, err := readRegular(v.ctx, v.root, name, artifact.Size)
	if err != nil {
		return err
	}
	if err := artifact.verify(content, v.admission); err != nil {
		return err
	}
	delete(v.expected, name)
	return nil
}

func (v *artifactVerifier) account(info fs.FileInfo) error {
	if !info.Mode().IsRegular() {
		return ErrInvalid
	}
	if info.Size() > v.limits.MaxExpandedBytes-v.size {
		return ErrCapacity
	}
	v.size += info.Size()
	return nil
}

func (a Artifact) verify(content fileSnapshot, admission treeAdmission) error {
	if admission == sealedTree && content.mode.Perm() != a.fileMode(sealedTree) {
		return ErrIntegrity
	}
	if int64(len(content.data)) != a.Size || value.Hash(content.data) != a.Digest || (content.mode.Perm()&fileExecuteMask != 0) != a.Executable {
		return ErrIntegrity
	}
	return nil
}
