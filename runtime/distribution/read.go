package distribution

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"

	"github.com/Tangerg/frame/internal/boundedio"
	"github.com/Tangerg/frame/internal/localfile"
	"github.com/Tangerg/frame/sdk/go"
)

func admitFile(name string, mode fs.FileMode) error {
	if !mode.IsRegular() {
		return fmt.Errorf("%w: %q is not a regular file", frame.ErrInvalid, name)
	}
	if mode&specialFileModes != 0 {
		return fmt.Errorf("%w: %q has a setuid, setgid or sticky bit", frame.ErrInvalid, name)
	}
	return nil
}

// os.Root follows a link that stays inside it, so openArtifact looks at every
// part of the path.
func openArtifact(root *os.Root, name string) (*os.File, fs.FileInfo, error) {
	for i := range len(name) {
		if name[i] != '/' {
			continue
		}
		parent, err := root.Lstat(name[:i])
		if err != nil {
			return nil, nil, err
		}
		if !parent.IsDir() {
			return nil, nil, fmt.Errorf("%w: %q is not a directory", frame.ErrInvalid, name[:i])
		}
	}
	info, err := root.Lstat(name)
	if err != nil {
		return nil, nil, err
	}
	if err := admitFile(name, info.Mode()); err != nil {
		return nil, nil, err
	}
	return openObserved(root, name, info)
}

// openObserved refuses what has replaced the observed file or directory.
func openObserved(root *os.Root, name string, observed fs.FileInfo) (*os.File, fs.FileInfo, error) {
	file, opened, err := localfile.OpenEntryIn(root, name)
	if err != nil {
		return nil, nil, err
	}
	if !unchanged(observed, opened) {
		return nil, nil, errors.Join(replaced(name), file.Close())
	}
	return file, opened, nil
}

func unchanged(before, after fs.FileInfo) bool {
	return os.SameFile(before, after) && before.Mode() == after.Mode()
}

func replaced(name string) error {
	return fmt.Errorf("%w: something has changed or replaced %q", ErrIntegrity, name)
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
