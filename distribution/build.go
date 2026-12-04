package distribution

import (
	"archive/zip"
	"bytes"
	"context"
	json "encoding/json/v2"
	"errors"
	"io"
	"io/fs"
	"maps"
	"os"
	"slices"
	"time"

	"github.com/Tangerg/frame/internal/localfile"
	"github.com/Tangerg/frame/sdk/go"
)

// ReadSourceManifest reads a build recipe. Capture measures the listed files,
// so authors may omit artifact sizes and digests.
func ReadSourceManifest(path string, maxBytes int64) (Manifest, error) {
	data, err := localfile.ReadRegular(path, maxBytes)
	if err != nil {
		return Manifest{}, err
	}
	var manifest Manifest
	if err := json.Unmarshal(data, &manifest, json.RejectUnknownMembers(true)); err != nil {
		return Manifest{}, errors.Join(frame.ErrInvalid, err)
	}
	return manifest, nil
}

// Package holds the canonical release and the exact source bytes it describes.
type Package struct {
	release Release
	files   map[string]archiveFile
	total   int64
	limits  Limits
}

func (p Package) Release() Release { return p.release.snapshot() }

// Open returns an independent reader over a captured file, including manifest.json.
func (p Package) Open(name string) (*bytes.Reader, error) {
	file, ok := p.files[name]
	if !ok {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
	}
	return bytes.NewReader(file.data), nil
}

func Capture(ctx context.Context, source string, manifest Manifest, limits Limits) (Package, error) {
	limits, err := limits.resolve()
	if err != nil {
		return Package{}, err
	}
	if err := frame.ContextError(ctx); err != nil {
		return Package{}, err
	}
	input, err := os.OpenRoot(source)
	if err != nil {
		return Package{}, err
	}
	defer input.Close()
	manifest.Artifacts = slices.Clone(manifest.Artifacts)
	contents := Package{files: make(map[string]archiveFile), limits: limits}
	if err := contents.readArtifacts(ctx, input, manifest.Artifacts); err != nil {
		return Package{}, err
	}
	canonical, err := manifest.Canonical()
	if err != nil {
		return Package{}, err
	}
	if err := contents.addManifest(canonical.Bytes()); err != nil {
		return Package{}, err
	}
	contents.release, err = releaseFromCanonicalManifest(canonical)
	if err != nil {
		return Package{}, err
	}
	return contents, nil
}

// Build emits a deterministic archive and returns the release it contains.
func Build(ctx context.Context, source string, manifest Manifest, output io.Writer) (Release, error) {
	contents, err := Capture(ctx, source, manifest, Limits{})
	if err != nil {
		return Release{}, err
	}
	if err := contents.writeArchive(ctx, output); err != nil {
		return Release{}, err
	}
	return contents.release, nil
}

type archiveFile struct {
	data []byte
	mode fs.FileMode
}

func (c *Package) readArtifacts(ctx context.Context, input *os.Root, artifacts []Artifact) error {
	paths := reservedMetadataPaths()
	if len(artifacts)+len(paths) > c.limits.MaxEntries {
		return frame.ErrCapacity
	}
	for i, artifact := range artifacts {
		if err := paths.admitBounded(artifact.Path, fileEntry, c.limits.MaxEntries); err != nil {
			return err
		}
		var data bytes.Buffer
		content, err := captureArtifact(ctx, input, artifact.Path, c.limits.MaxExpandedBytes-c.total, &data)
		if err != nil {
			return err
		}
		c.total += content.size
		artifacts[i].Digest = content.digest
		artifacts[i].Size = content.size
		c.files[artifact.Path] = archiveFile{data: data.Bytes(), mode: artifact.fileMode(unsealedTree)}
	}
	return nil
}

func (c *Package) addManifest(data []byte) error {
	size := int64(len(data))
	if size > c.limits.MaxManifestBytes || size > c.limits.MaxExpandedBytes-c.total {
		return frame.ErrCapacity
	}
	c.total += size
	c.files[ManifestName] = archiveFile{data: data, mode: privateFileMode}
	return nil
}

// zipEpoch is the earliest time a ZIP entry can record. Every entry uses it,
// so equal contents always produce equal archive bytes.
var zipEpoch = time.Date(1980, time.January, 1, 0, 0, 0, 0, time.UTC)

func (c *Package) writeArchive(ctx context.Context, output io.Writer) (err error) {
	defer func() {
		if err != nil {
			err = errors.Join(err, frame.ContextError(ctx))
		}
	}()
	archive := zip.NewWriter(&limitedWriter{writer: output, remaining: c.limits.MaxArchiveBytes})
	for _, name := range slices.Sorted(maps.Keys(c.files)) {
		if err := frame.ContextError(ctx); err != nil {
			return errors.Join(err, archive.Close())
		}
		// Stored entries avoid a package tool producing an archive that its own
		// expansion-ratio policy would reject for highly compressible resources.
		file := c.files[name]
		header := &zip.FileHeader{Name: name, Method: zip.Store, Modified: zipEpoch}
		header.SetMode(file.mode)
		writer, err := archive.CreateHeader(header)
		if err != nil {
			return errors.Join(err, archive.Close())
		}
		if _, err := writer.Write(file.data); err != nil {
			return errors.Join(err, archive.Close())
		}
	}
	return archive.Close()
}

type limitedWriter struct {
	writer    io.Writer
	remaining int64
}

func (w *limitedWriter) Write(data []byte) (int, error) {
	if int64(len(data)) > w.remaining {
		return 0, frame.ErrCapacity
	}
	n, err := w.writer.Write(data)
	w.remaining -= int64(n)
	return n, err
}
