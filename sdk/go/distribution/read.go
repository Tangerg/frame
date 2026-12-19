package distribution

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"

	"github.com/Tangerg/frame/internal/boundedio"
	"github.com/Tangerg/frame/sdk/go"
	"github.com/Tangerg/frame/sdk/go/value"
)

// A capture measures the bytes and mode of the same opened file.
type artifactCapture struct {
	digest value.Digest
	size   int64
	mode   fs.FileMode
}

// The caller supplies a destination only when it needs the verified bytes.
// Inspection alone streams directly into the digest.
func captureArtifact(ctx context.Context, root *os.Root, name string, limit int64, contents *[]byte) (_ artifactCapture, err error) {
	file, info, err := openArtifact(root, name, limit)
	if err != nil {
		return artifactCapture{}, err
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	if contents == nil {
		return measureArtifact(ctx, file, info.Mode(), limit)
	}
	data, err := readBounded(ctx, file, info.Size(), limit)
	if err != nil {
		return artifactCapture{}, err
	}
	*contents = data
	return artifactCapture{digest: value.Hash(data), size: int64(len(data)), mode: info.Mode()}, nil
}

func measureArtifact(ctx context.Context, input io.Reader, mode fs.FileMode, limit int64) (artifactCapture, error) {
	// Discard can reuse its copy buffer across all entries in the tree.
	digest := value.NewDigester()
	size, err := copyBounded(ctx, io.Discard, io.TeeReader(input, digest), limit)
	if err != nil {
		return artifactCapture{}, err
	}
	return artifactCapture{digest: digest.Digest(), size: size, mode: mode}, nil
}

func openArtifact(root *os.Root, name string, limit int64) (*os.File, fs.FileInfo, error) {
	// Root confines lookups but permits links within it. Artifact names
	// already passed path admission and must be literal at every component.
	for i := range len(name) {
		if name[i] != '/' {
			continue
		}
		if parent, err := root.Lstat(name[:i]); err != nil || !parent.IsDir() {
			return nil, nil, errors.Join(ErrIntegrity, err)
		}
	}
	info, err := root.Lstat(name)
	if err != nil || !info.Mode().IsRegular() {
		return nil, nil, errors.Join(ErrIntegrity, err)
	}
	file, opened, err := openObserved(root, name, info)
	if err != nil {
		return nil, nil, err
	}
	if opened.Size() > limit {
		return nil, nil, errors.Join(ErrIntegrity, file.Close())
	}
	if opened.Mode()&specialFileModes != 0 {
		return nil, nil, errors.Join(frame.ErrInvalid, file.Close())
	}
	return file, opened, nil
}

type contextReader struct {
	ctx    context.Context
	reader io.Reader
}

func (r contextReader) Read(buffer []byte) (int, error) {
	if err := frame.ContextError(r.ctx); err != nil {
		return 0, err
	}
	n, err := r.reader.Read(buffer)
	if err != nil && !errors.Is(err, io.EOF) {
		err = errors.Join(err, frame.ContextError(r.ctx))
	}
	return n, err
}

func readBounded(ctx context.Context, reader io.Reader, size, limit int64) ([]byte, error) {
	if err := frame.ContextError(ctx); err != nil {
		return nil, err
	}
	return boundedio.ReadAll(contextReader{ctx, reader}, size, limit)
}

func copyBounded(ctx context.Context, writer io.Writer, reader io.Reader, limit int64) (int64, error) {
	return boundedio.Copy(writer, contextReader{ctx, reader}, limit)
}
