package distribution

import (
	"archive/zip"
	"bytes"
	"context"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"slices"
	"time"

	"github.com/Tangerg/frame/internal/localfile"
	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

// ReadSourceManifest reads the manifest of a source tree. It may leave out the
// size and digest of an artifact, because Capture and Build measure them.
func ReadSourceManifest(path string, maxBytes int64) (Manifest, error) {
	data, err := localfile.ReadRegular(path, maxBytes)
	if err != nil {
		return Manifest{}, err
	}
	var manifest Manifest
	if err := json.Unmarshal(data, &manifest, json.RejectUnknownMembers(true)); err != nil {
		return Manifest{}, fmt.Errorf("%w: %s: %w", frame.ErrInvalid, path, err)
	}
	return manifest, nil
}

// Package is a captured release. Later changes to its source do not affect it.
type Package struct {
	release Release
	files   map[string]archiveFile
	budget  budget
}

func (p Package) Release() Release { return p.release.snapshot() }

// Open accepts the path of an artifact and ManifestName.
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
	input, err := localfile.OpenRoot(source)
	if err != nil {
		return Package{}, err
	}
	defer input.Close()
	manifest.Artifacts = slices.Clone(manifest.Artifacts)
	contents := Package{files: make(map[string]archiveFile), budget: budget{limits: limits}}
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

// Build writes the source as an archive. The same content always gives the same
// bytes.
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
	for i, artifact := range artifacts {
		if err := paths.admitBounded(artifact.Path, fileEntry, c.budget.limits.MaxEntries); err != nil {
			return err
		}
		data, err := c.readArtifact(ctx, input, artifact.Path)
		if err != nil {
			return err
		}
		artifacts[i].Digest = framevalue.Hash(data)
		artifacts[i].Size = int64(len(data))
		c.files[artifact.Path] = archiveFile{data: data, mode: artifact.fileMode(unsealedTree)}
	}
	return nil
}

func (c *Package) readArtifact(ctx context.Context, input *os.Root, name string) (_ []byte, err error) {
	file, info, err := openArtifact(input, name)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	if err := c.budget.admit(name, uint64(info.Size())); err != nil {
		return nil, err
	}
	return readBounded(ctx, file, info.Size(), info.Size())
}

func (c *Package) addManifest(data []byte) error {
	if err := c.budget.admit(ManifestName, uint64(len(data))); err != nil {
		return err
	}
	c.files[ManifestName] = archiveFile{data: data, mode: privateFileMode}
	return nil
}

var zipEpoch = time.Date(1980, time.January, 1, 0, 0, 0, 0, time.UTC)

func (c *Package) writeArchive(ctx context.Context, output io.Writer) (err error) {
	defer func() {
		if err != nil {
			err = errors.Join(err, frame.ContextError(ctx))
		}
	}()
	archive := zip.NewWriter(&limitedWriter{writer: output, limit: c.budget.limits.MaxArchiveBytes})
	for _, name := range slices.Sorted(maps.Keys(c.files)) {
		if err := frame.ContextError(ctx); err != nil {
			return err
		}
		file := c.files[name]
		header := &zip.FileHeader{Name: name, Method: zip.Store, Modified: zipEpoch}
		header.SetMode(file.mode)
		writer, err := archive.CreateHeader(header)
		if err != nil {
			return err
		}
		if _, err := writer.Write(file.data); err != nil {
			return err
		}
	}
	return archive.Close()
}

type limitedWriter struct {
	writer  io.Writer
	limit   int64
	written int64
}

func (w *limitedWriter) Write(data []byte) (int, error) {
	if int64(len(data)) > w.limit-w.written {
		return 0, archiveTooLarge(w.limit)
	}
	n, err := w.writer.Write(data)
	w.written += int64(n)
	return n, err
}
