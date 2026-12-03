package document

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"golang.org/x/sys/windows"
)

// NTFS offers no directory flush, so publication renames with write-through.
// The original root pins the directory name; the rename stays on its volume and
// refuses an existing destination.
func (s *PublicationStore) publish(from, to string) error {
	if !filepath.IsLocal(from) || !filepath.IsLocal(to) || filepath.Base(from) != from || filepath.Base(to) != to {
		return fs.ErrInvalid
	}
	source, err := windows.UTF16PtrFromString(filepath.Join(s.root.Name(), from))
	if err != nil {
		return err
	}
	target, err := windows.UTF16PtrFromString(filepath.Join(s.root.Name(), to))
	if err != nil {
		return err
	}
	if err := windows.MoveFileEx(source, target, windows.MOVEFILE_WRITE_THROUGH); err != nil {
		return &os.LinkError{Op: "rename", Old: from, New: to, Err: err}
	}
	return nil
}

func (s *PublicationStore) confirmPublication(name string) error {
	file, err := s.root.OpenFile(name, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	return errors.Join(file.Sync(), file.Close())
}
