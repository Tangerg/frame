package document

import (
	"errors"
	"os"

	"github.com/Tangerg/frame/internal/localfile"
)

func (s *PublicationStore) publish(from, to string) error {
	return localfile.RenameWriteThrough(s.root, from, to)
}

func (s *PublicationStore) confirmPublication(name string) error {
	file, err := s.root.OpenFile(name, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	return errors.Join(file.Sync(), file.Close())
}
