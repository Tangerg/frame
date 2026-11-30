package buildcheck

import (
	"encoding/json"
	"errors"
	"sync"
)

var ErrStaleRevision = errors.New("buildcheck: patch does not match the current source revision")

type SourceRevision struct {
	Revision uint64 `json:"revision"`
	Text     string `json:"text"`
}

type Source struct{ *sourceState }

type sourceState struct {
	mu sync.Mutex
	// Each immutable revision is its own writeback identity. Independent
	// sources can have the same sequence number.
	head *SourceRevision
}

func NewSource(text string) *Source {
	return &Source{&sourceState{head: &SourceRevision{Revision: 1, Text: text}}}
}

func (s *sourceState) Read() SourceRevision { return *s.capture() }

func (s *sourceState) capture() *SourceRevision {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.head
}

func (s *sourceState) Replace(text string) SourceRevision {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.replaceLocked(text)
}

func (s *sourceState) Apply(patch Patch) (SourceRevision, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.head != patch.base {
		return SourceRevision{}, ErrStaleRevision
	}
	return s.replaceLocked(patch.text), nil
}

func (s *sourceState) replaceLocked(text string) SourceRevision {
	s.head = &SourceRevision{Revision: s.head.Revision + 1, Text: text}
	return *s.head
}

type Patch struct {
	base *SourceRevision
	text string
}

func (p Patch) ExpectedRevision() uint64 {
	if p.base == nil {
		return 0
	}
	return p.base.Revision
}

func (p Patch) Text() string { return p.text }

func (p Patch) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		ExpectedRevision uint64 `json:"expectedRevision"`
		Text             string `json:"text"`
	}{ExpectedRevision: p.ExpectedRevision(), Text: p.Text()})
}
