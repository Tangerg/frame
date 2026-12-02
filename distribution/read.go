package distribution

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"

	"github.com/Tangerg/frame"
	"github.com/Tangerg/frame/internal/boundedio"
	"github.com/Tangerg/frame/internal/localfile"
)

// Bytes and permissions come from the same opened file, so an executable flag
// is always checked against the content that was read.
type fileSnapshot struct {
	data []byte
	mode fs.FileMode
}

func readRegular(ctx context.Context, root *os.Root, name string, limit int64) (_ fileSnapshot, err error) {
	if !validPath(name) {
		return fileSnapshot{}, ErrInvalid
	}
	// A symbolic link is never an artifact, even when it resolves inside root.
	if info, err := root.Lstat(name); err != nil || !info.Mode().IsRegular() {
		return fileSnapshot{}, errors.Join(ErrIntegrity, err)
	}
	file, err := localfile.OpenRegularIn(root, name)
	if err != nil {
		return fileSnapshot{}, err
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	opened, err := file.Stat()
	if err != nil {
		return fileSnapshot{}, err
	}
	if opened.Size() > limit {
		return fileSnapshot{}, ErrIntegrity
	}
	if opened.Mode()&specialFileModes != 0 {
		return fileSnapshot{}, ErrInvalid
	}
	data, err := readBounded(ctx, file, limit)
	if err != nil {
		return fileSnapshot{}, err
	}
	return fileSnapshot{data: data, mode: opened.Mode()}, nil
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
