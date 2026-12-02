package distribution

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"

	"github.com/Tangerg/frame"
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
	if limit < 0 {
		return nil, ErrCapacity
	}
	reader = contextReader{ctx, reader}
	data, err := io.ReadAll(io.LimitReader(reader, limit))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) < limit {
		return data, nil
	}
	// Probe separately so the full positive int64 range cannot overflow into
	// a negative LimitedReader bound and silently discard the original bytes.
	var extra [1]byte
	if n, err := io.ReadFull(reader, extra[:]); n != 0 {
		return nil, ErrCapacity
	} else if !errors.Is(err, io.EOF) {
		return nil, err
	}
	return data, nil
}
