package localfile

import (
	"errors"
	"fmt"
	"io/fs"
	"os"

	"github.com/Tangerg/frame/internal/boundedio"
	"github.com/Tangerg/frame/sdk/go"
)

func ReadRegular(path string, limit int64) (_ []byte, err error) {
	file, info, err := OpenRegular(path)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	data, err := boundedio.ReadAll(file, info.Size(), limit)
	if errors.Is(err, boundedio.ErrTooLarge) {
		return nil, fmt.Errorf("%w: %s has more than %d bytes", frame.ErrCapacity, path, limit)
	}
	return data, err
}

// OpenRoot is os.OpenRoot, except that it refuses a FIFO. The trailing slash does
// that. Without it, os.OpenRoot waits for a writer.
func OpenRoot(path string) (*os.Root, error) {
	if nonblocking != 0 && path != "" && !os.IsPathSeparator(path[len(path)-1]) {
		path += "/"
	}
	return os.OpenRoot(path)
}

const readFlags = os.O_RDONLY | nonblocking

func OpenRegular(path string) (*os.File, fs.FileInfo, error) {
	return regular(opened(os.OpenFile(path, readFlags, 0)))
}

func OpenRegularIn(root *os.Root, path string) (*os.File, fs.FileInfo, error) {
	return regular(OpenEntryIn(root, path))
}

func OpenEntryIn(root *os.Root, path string) (*os.File, fs.FileInfo, error) {
	return opened(root.OpenFile(path, readFlags, 0))
}

func opened(f *os.File, err error) (*os.File, fs.FileInfo, error) {
	if err != nil {
		return nil, nil, err
	}
	info, err := f.Stat()
	if err != nil {
		return nil, nil, errors.Join(err, f.Close())
	}
	return f, info, nil
}

var errNotRegular = fmt.Errorf("%w: it is not a regular file", fs.ErrInvalid)

func regular(f *os.File, info fs.FileInfo, err error) (*os.File, fs.FileInfo, error) {
	if err != nil {
		return nil, nil, err
	}
	if !info.Mode().IsRegular() {
		err = &fs.PathError{Op: "open", Path: f.Name(), Err: errNotRegular}
		return nil, nil, errors.Join(err, f.Close())
	}
	return f, info, nil
}
