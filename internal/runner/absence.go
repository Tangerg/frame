package runner

import (
	"context"

	"github.com/Tangerg/frame/sdk/go"
)

type AttemptRef struct {
	AttemptID string `json:"attemptId"`
	Epoch     uint64 `json:"epoch"`
	RunnerID  string `json:"runnerId"`
}

func (r AttemptRef) Validate() error {
	if !frame.ValidName(r.AttemptID) || !frame.ValidName(r.RunnerID) || r.Epoch == 0 {
		return frame.ErrInvalid
	}
	return nil
}

type AbsenceProof struct {
	AttemptRef
	FenceEpoch uint64 `json:"fenceEpoch"`
}

func (p AbsenceProof) validate() error {
	if p.AttemptRef.Validate() != nil || p.FenceEpoch <= p.Epoch {
		return frame.ErrInvalid
	}
	return nil
}

func (s *Server) ProveAbsent(ctx context.Context, request AttemptRef) (AbsenceProof, error) {
	if err := frame.ContextError(ctx); err != nil {
		return AbsenceProof{}, err
	}
	if err := request.Validate(); err != nil {
		return AbsenceProof{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.shutdown.Started() || s.phase != authorityAdmitting || s.id != request.RunnerID || s.journal.Epoch <= request.Epoch {
		return AbsenceProof{}, ErrUnknown
	}
	if _, exists, err := s.lookupAttempt(request.AttemptID); err != nil || exists {
		return AbsenceProof{}, ErrUnknown
	}
	return AbsenceProof{AttemptRef: request, FenceEpoch: s.journal.Epoch}, nil
}
