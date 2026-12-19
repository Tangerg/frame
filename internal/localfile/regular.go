package localfile

import (
	"errors"
	"fmt"
	"io/fs"
	"os"

	"github.com/Tangerg/frame/internal/boundedio"
)

// ReadRegular reads at most limit bytes, probing one more so that a longer
// file is refused rather than truncated.
func ReadRegular(path string, limit int64) (_ []byte, err error) {
	file, info, err := OpenRegular(path)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	data, err := boundedio.ReadAll(file, info.Size(), limit)
	if err == boundedio.ErrTooLarge {
		return nil, fmt.Errorf("localfile: %s exceeds %d bytes: %w", path, limit, err)
	}
	return data, err
}

// On Unix the final component must be resolved as a directory before
// open can wait for a FIFO writer. Leave empty and absolute root paths alone.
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

// OpenEntryIn lets the caller check the opened identity and type before
// using it. Even a previously visited directory can now be a FIFO.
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

func regular(f *os.File, info fs.FileInfo, err error) (*os.File, fs.FileInfo, error) {
	if err != nil {
		return nil, nil, err
	}
	if !info.Mode().IsRegular() {
		err = &fs.PathError{Op: "open regular file", Path: f.Name(), Err: fs.ErrInvalid}
		return nil, nil, errors.Join(err, f.Close())
	}
	return f, info, nil
}
