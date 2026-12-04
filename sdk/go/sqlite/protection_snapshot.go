package sqlite

import (
	"context"
	"errors"
	"slices"

	framehost "github.com/Tangerg/frame/sdk/go/host"
)

// Terminal labels cannot release protection before their original proof has
// passed the same admission as a direct lookup, including during reconstruction.
type protectionSnapshot struct {
	attempts []framehost.AttemptRecord
	uses     []UseRecord
}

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
		snapshot, err := readProtectionSnapshot(ctx, tx)
		if err != nil {
			return err
		}
		result.Attempts, result.Uses = snapshot.attempts, snapshot.uses
		realms, err := tx.QueryContext(ctx, `SELECT id,epoch,destroyed FROM frame_realms ORDER BY id,epoch`)
		if err != nil {
			return err
		}
		for realms.Next() {
			var realm RealmState
			if err := realms.Scan(&realm.ID, &realm.Epoch, &realm.Destroyed); err != nil {
				return errors.Join(err, realms.Close())
			}
			result.Realms = append(result.Realms, realm)
		}
		if err := errors.Join(realms.Err(), realms.Close()); err != nil {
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

func readProtectionSnapshot(ctx context.Context, tx Reader) (protectionSnapshot, error) {
	attempts, err := scanRecords(ctx, tx, attemptRecords+" ORDER BY id", (*protectedRecord).attempt)
	if err != nil {
		return protectionSnapshot{}, err
	}
	uses, err := scanRecords(ctx, tx, useRecords+" ORDER BY id", (*protectedRecord).use)
	if err != nil {
		return protectionSnapshot{}, err
	}
	return protectionSnapshot{attempts: attempts, uses: uses}, nil
}

func (s protectionSnapshot) dependencies() []framehost.ReleaseRef {
	var dependencies []framehost.ReleaseRef
	for _, record := range s.attempts {
		if !record.ExitProven() {
			dependencies = append(dependencies, record.Attempt.Binding().Dependencies()...)
		}
	}
	for _, record := range s.uses {
		if !record.Released() {
			dependencies = append(dependencies, record.Approval.Binding.Dependencies()...)
		}
	}
	return framehost.CompactReleases(dependencies)
}

func (s protectionSnapshot) requiresRecovery() bool {
	return slices.ContainsFunc(s.attempts, func(record framehost.AttemptRecord) bool { return record.State().Pending() }) ||
		slices.ContainsFunc(s.uses, func(record UseRecord) bool { return !record.Released() })
}
