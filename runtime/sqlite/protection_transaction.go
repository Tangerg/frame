package sqlite

import (
	"context"
	"errors"

	framehost "github.com/Tangerg/frame/runtime/host"
)

func (s *storeAuthority) protectionTransaction(ctx context.Context, apply func(*transactionAccess) error) (framehost.CommitState, error) {
	state, err := s.transact(ctx, writeTransaction, apply, s.admission.RequireRecovery)
	if errors.Is(err, errProtectionIntegrity) {
		s.admission.RequireRecovery(err)
	}
	return state, err
}

func (s *storeAuthority) releaseProtection(ctx context.Context, apply func(context.Context, Executor) error) error {
	return s.admission.Maintenance(ctx, func(ctx context.Context) error {
		_, err := s.protectionTransaction(ctx, func(tx *transactionAccess) error { return apply(ctx, tx) })
		return err
	})
}
