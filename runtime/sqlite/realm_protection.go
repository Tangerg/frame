package sqlite

import (
	"context"

	framehost "github.com/Tangerg/frame/runtime/host"
)

const openRealmAttempts = attemptRecords + `
	JOIN frame_realms ON frame_realms.id=frame_attempts.realm
	WHERE frame_attempts.proof IS NULL`
const openRealmUses = useRecords + `
	JOIN frame_realms ON frame_realms.id=frame_use_approvals.realm
	WHERE frame_use_approvals.proof IS NULL`

// DestroyedRealmAttempts reads the approvals whose Realm has supplied a
// durable destruction witness and still owes execution exit evidence.
func (s *storeAuthority) DestroyedRealmAttempts(ctx context.Context) ([]framehost.AttemptRecord, error) {
	return readRecords(ctx, s, openRealmAttempts+` AND frame_realms.destroyed=1 ORDER BY frame_attempts.realm,frame_attempts.id`,
		(*protectedRecord).attempt, nil)
}

type RealmProtection struct {
	Attempts []framehost.Attempt
	Uses     []framehost.UseApproval
}

// UnsettledRealmProtection reads the held approvals of registered Realms
// together from one committed view.
func (s *storeAuthority) UnsettledRealmProtection(ctx context.Context) (RealmProtection, error) {
	var result RealmProtection
	err := s.Read(ctx, func(tx Reader) error {
		if err := visitRecords(ctx, tx, openRealmAttempts+` ORDER BY frame_attempts.realm,frame_attempts.id`,
			(*protectedRecord).attempt, func(record framehost.AttemptRecord) {
				result.Attempts = append(result.Attempts, record.Attempt)
			}); err != nil {
			return err
		}
		return visitRecords(ctx, tx, openRealmUses+` ORDER BY frame_use_approvals.realm,frame_use_approvals.id`,
			(*protectedRecord).use, func(record UseRecord) {
				result.Uses = append(result.Uses, record.Approval)
			})
	})
	if err != nil {
		return RealmProtection{}, err
	}
	return result, nil
}
