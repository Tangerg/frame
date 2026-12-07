package sqlite

import (
	"context"

	framehost "github.com/Tangerg/frame/sdk/go/host"
)

type RecordedExitProof struct {
	AttemptID string
	Scope     string
	ProofID   string
}

// RealmState contains no session or resume credential.
type RealmState struct {
	ID, Epoch string
	Destroyed bool
}

type ProtectionObservation struct {
	Realms   []RealmState
	Attempts []framehost.AttemptRecord
	Uses     []UseRecord
	Proofs   []RecordedExitProof
}

// ObserveProtection reads independent execution and Use settlement alongside
// any proof already recorded for them, in the same committed view.
func (s *storeAuthority) ObserveProtection(ctx context.Context) (ProtectionObservation, error) {
	var result ProtectionObservation
	err := s.Read(ctx, func(tx Reader) error {
		if err := visitProtection(ctx, tx, func(record framehost.AttemptRecord) {
			result.Attempts = append(result.Attempts, record)
		}, func(record UseRecord) {
			result.Uses = append(result.Uses, record)
		}); err != nil {
			return err
		}
		realms, err := tx.QueryContext(ctx, `SELECT id,epoch,destroyed FROM frame_realms ORDER BY id,epoch`)
		if err != nil {
			return err
		}
		defer realms.Close()
		for realms.Next() {
			var realm RealmState
			if err := realms.Scan(&realm.ID, &realm.Epoch, &realm.Destroyed); err != nil {
				return err
			}
			result.Realms = append(result.Realms, realm)
		}
		if err := realms.Err(); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT attempt_id,scope,proof_id FROM frame_exit_proofs ORDER BY attempt_id,scope`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var proof RecordedExitProof
			if err := rows.Scan(&proof.AttemptID, &proof.Scope, &proof.ProofID); err != nil {
				return err
			}
			result.Proofs = append(result.Proofs, proof)
		}
		return rows.Err()
	})
	if err != nil {
		return ProtectionObservation{}, err
	}
	return result, nil
}

// A projection can discard settled rows only after their original evidence
// has passed the same checks as a direct lookup.
func visitProtection(ctx context.Context, tx Reader, attempt func(framehost.AttemptRecord), use func(UseRecord)) error {
	if err := visitRecords(ctx, tx, orderedAttempts, (*protectedRecord).attempt, attempt); err != nil {
		return err
	}
	return visitRecords(ctx, tx, orderedUses, (*protectedRecord).use, use)
}

// ExecutionDependencies is deliberately separate from business Held queries.
// A Ready idle instance may be retired first; its protection remains here until
// actual exit is confirmed, including attempts with an unknown creation result.
func (s *storeAuthority) ExecutionDependencies(ctx context.Context) ([]framehost.ReleaseRef, error) {
	var dependencies []framehost.ReleaseRef
	err := s.Read(ctx, func(tx Reader) error {
		return visitProtection(ctx, tx, func(record framehost.AttemptRecord) {
			if !record.ExitProven() {
				dependencies = append(dependencies, record.Attempt.Binding().Dependencies()...)
			}
		}, func(record UseRecord) {
			if !record.Released() {
				dependencies = append(dependencies, record.Approval.Binding.Dependencies()...)
			}
		})
	})
	if err != nil {
		return nil, err
	}
	return framehost.CompactReleases(dependencies), nil
}

func requiresProtectionRecovery(ctx context.Context, tx Reader) (bool, error) {
	var required bool
	err := visitProtection(ctx, tx, func(record framehost.AttemptRecord) {
		required = required || record.State().Pending()
	}, func(record UseRecord) {
		required = required || !record.Released()
	})
	return required, err
}
