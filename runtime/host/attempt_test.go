package host_test

import (
	"context"
	"errors"
	"testing"

	"github.com/Tangerg/frame/internal/testcheck"
	framehost "github.com/Tangerg/frame/runtime/host"
)

type attemptStore struct {
	record  func() (framehost.CommitState, error)
	settled bool
}

func (s *attemptStore) RecordAttempt(context.Context, framehost.Attempt) (framehost.CommitState, error) {
	return s.record()
}

func (s *attemptStore) SettleAttempt(context.Context, framehost.Attempt, framehost.ExitProof) error {
	s.settled = true
	return nil
}

func TestAttemptProtectionSettlesWhateverMayHaveBeenApproved(t *testing.T) {
	interrupted := errors.New("approval interrupted")
	for name, test := range map[string]struct {
		record func() (framehost.CommitState, error)
		owed   bool
	}{
		"refused":              {func() (framehost.CommitState, error) { return framehost.NotCommitted, interrupted }, false},
		"approved":             {func() (framehost.CommitState, error) { return framehost.Committed, nil }, true},
		"lost acknowledgement": {func() (framehost.CommitState, error) { return framehost.CommitIndeterminate, interrupted }, true},
		"interrupted":          {func() (framehost.CommitState, error) { panic(interrupted) }, true},
	} {
		t.Run(name, func(t *testing.T) {
			store := &attemptStore{record: test.record}
			attempt := framehost.Attempt{ID: "execution", Realm: "realm"}
			protection := framehost.NewAttemptProtection(store, attempt)
			proof := attempt.LocalExit("not-started", "original execution never started")
			testcheck.NoError(t, protection.Settle(t.Context(), proof))
			testcheck.Equal(t, store.settled, false, "settled an attempt that was never submitted")
			func() {
				defer func() { _ = recover() }()
				_ = protection.Approve(t.Context())
			}()
			testcheck.NoError(t, protection.Settle(t.Context(), proof))
			testcheck.Equal(t, store.settled, test.owed, "settlement of the original approval")
		})
	}
}
