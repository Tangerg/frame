package localfile

import (
	"errors"
	"fmt"
	"io/fs"
	"os"

	"github.com/Tangerg/frame/internal/boundedio"
)

var ErrTooLarge = errors.New("localfile: file exceeds its read limit")

// ReadRegular reads at most limit bytes, probing one more so that a longer
// file is refused rather than truncated.
func ReadRegular(path string, limit int64) ([]byte, error) {
	file, err := OpenRegular(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := boundedio.ReadAll(file, limit)
	if err == boundedio.ErrTooLarge {
		return nil, fmt.Errorf("%w: %s exceeds %d bytes", ErrTooLarge, path, limit)
	}
	return data, err
}

func OpenRegular(path string) (*os.File, error) {
	return regular(os.OpenFile(path, os.O_RDONLY|nonblocking, 0))
}

func OpenRegularIn(root *os.Root, path string) (*os.File, error) {
	return regular(root.OpenFile(path, os.O_RDONLY|nonblocking, 0))
}

func regular(f *os.File, err error) (*os.File, error) {
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err == nil && !info.Mode().IsRegular() {
		err = &fs.PathError{Op: "open regular file", Path: f.Name(), Err: fs.ErrInvalid}
	}
	if err != nil {
		return nil, errors.Join(err, f.Close())
	}
	return f, nil
}
