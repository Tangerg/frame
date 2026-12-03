//go:build !windows

package document

import "errors"

func (s *PublicationStore) publish(from, to string) error {
	if err := s.root.Link(from, to); err != nil {
		return err
	}
	return s.confirmPublication(to)
}

// confirmPublication makes the new directory entry durable.
func (s *PublicationStore) confirmPublication(string) error {
	directory, err := s.root.Open(".")
	if err != nil {
		return err
	}
	return errors.Join(directory.Sync(), directory.Close())
}
