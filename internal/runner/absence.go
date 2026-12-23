package runner

import (
	"context"

	"github.com/Tangerg/frame/sdk/go"
)

// AttemptRef binds creation and control to the authority approved before dispatch.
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

// AbsenceProof states that the attempt's own runner held no record of it after
// sealing its epoch, so the attempt never started and never will.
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

// ProveAbsent reads the original journal and its durable creation fence under
// one lock. A replacement authority cannot prove absence for its predecessor,
// including when it replaces that authority between a client's control calls.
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
