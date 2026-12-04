package distribution

import (
	"archive/zip"
	"bytes"
	"context"
	"io"
	"io/fs"
	"os"

	"github.com/Tangerg/frame/sdk/go"
	"github.com/Tangerg/frame/sdk/go/value"
)

type VerifiedArchive struct {
	ArchiveDigest value.Digest
	Release       Release
}

// VerifyArchive derives the digest and release from one bounded capture. An
// expected digest pins that capture before decoding; trust belongs to the
// application consuming the verified result.
func VerifyArchive(ctx context.Context, name string, expected *value.Digest, limits Limits) (VerifiedArchive, error) {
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
	var manifest bytes.Buffer
	if _, err := transferArchiveEntry(ctx, a.manifest, &manifest); err != nil {
		return Release{}, err
	}
	release, err := parseRelease(manifest.Bytes())
	if err != nil {
		return Release{}, err
	}
	artifacts := expectArtifacts(release.Manifest)
	for _, entry := range a.files {
		if entry == a.manifest {
			continue
		}
		if err := artifacts.check(entry.Name, unsealedTree, func(limit int64) (artifactCapture, error) {
			if entry.UncompressedSize64 > uint64(limit) {
				return artifactCapture{}, ErrIntegrity
			}
			return measureArtifact(io.Discard, func(writer io.Writer) (int64, fs.FileMode, error) {
				size, err := transferArchiveEntry(ctx, entry, writer)
				return size, entry.Mode(), err
			})
		}); err != nil {
			return Release{}, err
		}
	}
	if err := artifacts.complete(); err != nil {
		return Release{}, err
	}
	return release, nil
}

func transferArchiveEntry(ctx context.Context, entry *zip.File, writer io.Writer) (size int64, err error) {
	err = withArchiveEntry(entry, func(reader io.Reader) error {
		copied, copyErr := copyBounded(ctx, writer, reader, int64(entry.UncompressedSize64))
		size = copied
		return copyErr
	})
	return size, err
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
		return Release{}, frame.ErrInvalid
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
	verifier := treeVerifier{ctx: ctx, root: root, admission: admission, limits: limits, artifacts: expectArtifacts(release.Manifest)}
	paths := pathInventory{}
	if err := paths.walk(ctx, root, limits.MaxEntries, verifier.visit); err != nil {
		return Release{}, err
	}
	if err := verifier.artifacts.complete(); err != nil {
		return Release{}, err
	}
	return release, nil
}

func readReleaseMetadata(ctx context.Context, root *os.Root, limit int64) (Release, error) {
	var manifest bytes.Buffer
	if _, _, err := transferRegular(ctx, root, ManifestName, limit, &manifest); err != nil {
		return Release{}, err
	}
	return parseRelease(manifest.Bytes())
}

type treeVerifier struct {
	admission treeAdmission
	ctx       context.Context
	root      *os.Root
	limits    Limits
	artifacts artifactInventory
	size      int64
}

func (v *treeVerifier) visit(name string, entry fs.DirEntry) error {
	info, err := entry.Info()
	if err != nil {
		return err
	}
	if info.Mode()&specialFileModes != 0 {
		return frame.ErrInvalid
	}
	if info.IsDir() {
		if v.admission == sealedTree && !modesMatch(info.Mode(), sealedDirectoryMode) {
			return ErrIntegrity
		}
		return nil
	}
	if err := v.account(info); err != nil {
		return err
	}
	if isReleaseMetadata(name) {
		if v.admission == sealedTree && !modesMatch(info.Mode(), sealedFileMode) {
			return ErrIntegrity
		}
		return nil
	}
	return v.artifacts.check(name, v.admission, func(limit int64) (artifactCapture, error) {
		return captureArtifact(v.ctx, v.root, name, limit, io.Discard)
	})
}

func (v *treeVerifier) account(info fs.FileInfo) error {
	if !info.Mode().IsRegular() {
		return frame.ErrInvalid
	}
	if info.Size() > v.limits.MaxExpandedBytes-v.size {
		return frame.ErrCapacity
	}
	v.size += info.Size()
	return nil
}

type artifactInventory map[string]Artifact

func expectArtifacts(manifest Manifest) artifactInventory {
	expected := make(artifactInventory, len(manifest.Artifacts))
	for _, artifact := range manifest.Artifacts {
		expected[artifact.Path] = artifact
	}
	return expected
}

func (expected artifactInventory) check(name string, admission treeAdmission, capture func(limit int64) (artifactCapture, error)) error {
	artifact, ok := expected[name]
	if !ok {
		return ErrIntegrity
	}
	content, err := capture(artifact.Size)
	if err != nil {
		return err
	}
	if err := artifact.verify(content, admission); err != nil {
		return err
	}
	delete(expected, name)
	return nil
}

func (expected artifactInventory) complete() error {
	if len(expected) != 0 {
		return ErrIntegrity
	}
	return nil
}

func (a Artifact) verify(content artifactCapture, admission treeAdmission) error {
	if admission == sealedTree && !modesMatch(content.mode, a.fileMode(sealedTree)) {
		return ErrIntegrity
	}
	if content.size != a.Size || content.digest != a.Digest {
		return ErrIntegrity
	}
	if enforcesExecutableBit && (content.mode.Perm()&fileExecuteMask != 0) != a.Executable {
		return ErrIntegrity
	}
	return nil
}
