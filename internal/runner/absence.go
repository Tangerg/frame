package runner

import (
	"cmp"
	"context"
	"errors"
	"fmt"

	"github.com/Tangerg/frame/sdk/go"
)

type AttemptRef struct {
	AttemptID string `json:"attemptId"`
	Epoch     uint64 `json:"epoch"`
	RunnerID  string `json:"runnerId"`
}

func (r AttemptRef) Validate() error {
	if err := cmp.Or(frame.ValidateName("attempt ID", r.AttemptID), frame.ValidateName("runner ID", r.RunnerID)); err != nil {
		return err
	}
	if r.Epoch == 0 {
		return fmt.Errorf("%w: the attempt %s has no epoch", frame.ErrInvalid, r.AttemptID)
	}
	return nil
}

type AbsenceProof struct {
	AttemptRef
	FenceEpoch uint64 `json:"fenceEpoch"`
}

func (p AbsenceProof) validate() error {
	if err := p.AttemptRef.Validate(); err != nil {
		return err
	}
	if p.FenceEpoch <= p.Epoch {
		return fmt.Errorf("%w: the fence epoch %d does not exclude the epoch %d of the attempt %s", frame.ErrInvalid, p.FenceEpoch, p.Epoch, p.AttemptID)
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
	unproven := fmt.Errorf("%w: the runner cannot prove that attempt %s never started", ErrUnknown, request.AttemptID)
	if s.shutdown.Started() || s.phase != authorityAdmitting || s.id != request.RunnerID || s.journal.Epoch <= request.Epoch {
		return AbsenceProof{}, unproven
	}
	if _, exists, err := s.lookupAttemptLocked(request.AttemptID); err != nil || exists {
		return AbsenceProof{}, errors.Join(unproven, err)
	}
	return AbsenceProof{AttemptRef: request, FenceEpoch: s.journal.Epoch}, nil
}
