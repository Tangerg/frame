package localfile

import (
	"errors"
	"os"
	"path/filepath"
)

// TemporaryDirectory keeps the creation identity needed to reject a replaced
// pathname during cleanup.
type TemporaryDirectory struct {
	path     string
	original os.FileInfo
}

func NewTemporaryDirectory(parent, pattern string) (*TemporaryDirectory, error) {
	if parent == "" {
		parent = os.TempDir()
	}
	parent, err := filepath.Abs(parent)
	if err != nil {
		return nil, err
	}
	path, err := os.MkdirTemp(parent, pattern)
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(path)
	if err != nil {
		return nil, errors.Join(err, os.Remove(path))
	}
	original, statErr := root.Stat(".")
	if err := errors.Join(statErr, root.Close()); err != nil {
		return nil, errors.Join(err, os.Remove(path))
	}
	return &TemporaryDirectory{path: path, original: original}, nil
}

func (d *TemporaryDirectory) Path() string { return d.path }

func (d *TemporaryDirectory) Remove() error {
	current, err := os.Lstat(d.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !os.SameFile(d.original, current) {
		return &os.PathError{Op: "remove", Path: d.path, Err: errors.New("temporary path no longer names its original directory")}
	}
	return os.RemoveAll(d.path)
}
