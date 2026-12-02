package distribution

import (
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"io/fs"
	"os"

	"github.com/Tangerg/frame"
	"github.com/Tangerg/frame/internal/boundedio"
	"github.com/Tangerg/frame/internal/localfile"
	"github.com/Tangerg/frame/value"
)

// A capture measures the bytes and mode of the same opened file.
type artifactCapture struct {
	digest value.Digest
	size   int64
	mode   fs.FileMode
}

func captureArtifact(ctx context.Context, root *os.Root, name string, limit int64, output io.Writer) (artifactCapture, error) {
	return measureArtifact(output, func(writer io.Writer) (int64, fs.FileMode, error) {
		return transferRegular(ctx, root, name, limit, writer)
	})
}

func measureArtifact(output io.Writer, transfer func(io.Writer) (int64, fs.FileMode, error)) (artifactCapture, error) {
	digest := sha256.New()
	size, mode, err := transfer(io.MultiWriter(output, digest))
	if err != nil {
		return artifactCapture{}, err
	}
	return artifactCapture{digest: value.DigestOf([sha256.Size]byte(digest.Sum(nil))), size: size, mode: mode}, nil
}

func transferRegular(ctx context.Context, root *os.Root, name string, limit int64, output io.Writer) (_ int64, _ fs.FileMode, err error) {
	if !validPath(name) {
		return 0, 0, ErrInvalid
	}
	// A symbolic link is never an artifact, even when it resolves inside root.
	if info, err := root.Lstat(name); err != nil || !info.Mode().IsRegular() {
		return 0, 0, errors.Join(ErrIntegrity, err)
	}
	file, err := localfile.OpenRegularIn(root, name)
	if err != nil {
		return 0, 0, err
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	opened, err := file.Stat()
	if err != nil {
		return 0, 0, err
	}
	if opened.Size() > limit {
		return 0, 0, ErrIntegrity
	}
	if opened.Mode()&specialFileModes != 0 {
		return 0, 0, ErrInvalid
	}
	size, err := copyBounded(ctx, output, file, limit)
	return size, opened.Mode(), err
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
func readBounded(ctx context.Context, reader io.Reader, limit int64) ([]byte, error) {
	data, err := boundedio.ReadAll(contextReader{ctx, reader}, limit)
	return data, inputError(err)
}

func copyBounded(ctx context.Context, writer io.Writer, reader io.Reader, limit int64) (int64, error) {
	size, err := boundedio.Copy(writer, contextReader{ctx, reader}, limit)
	return size, inputError(err)
}

func inputError(err error) error {
	if err == boundedio.ErrTooLarge {
		return ErrCapacity
	}
	return err
}
