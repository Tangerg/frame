//go:build !windows

package document

import "github.com/Tangerg/frame/internal/localfile"

func (s *PublicationStore) publish(from, to string) error {
	if err := s.root.Link(from, to); err != nil {
		return err
	}
	return s.confirmPublication(to)
}

func (s *PublicationStore) confirmPublication(string) error {
	return localfile.SyncDirectory(s.root, ".")
}
