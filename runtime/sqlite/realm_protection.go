package sqlite

import (
	"context"
	"database/sql"
	json "encoding/json/v2"
	"errors"
	"maps"
	"slices"

	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/sdk/go"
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
		(*protectedRecord).attempt)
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

// SettleRealmExit settles what an earlier Host left behind once an exit in a
// Realm is proven: one Use with everything delegated through it or, without a
// useID, the whole execution. A scope of the current epoch only has to exist,
// because the Host that runs it settles it.
func (s *storeAuthority) SettleRealmExit(ctx context.Context, useID string, proof framehost.ExitProof) error {
	if !proof.Valid() {
		return frame.ErrInvalid
	}
	encodedUse, err := json.Marshal(UseProof{Realm: &proof})
	if err != nil {
		return err
	}
	encoded, err := json.Marshal(proof)
	if err != nil {
		return err
	}
	return s.releaseProtection(ctx, func(ctx context.Context, tx Executor) error {
		execution, err := exitedExecution(ctx, tx, proof)
		if err == nil && useID != "" {
			err = requireUse(ctx, tx, execution.ID, useID)
		}
		if err != nil || execution.Epoch == s.epoch {
			return err
		}
		covered, err := coveredUses(ctx, tx, execution.ID, useID)
		if err != nil {
			return err
		}
		for _, id := range covered {
			if _, err := tx.ExecContext(ctx, settleUse, encodedUse, id); err != nil {
				return err
			}
		}
		if useID != "" {
			return nil
		}
		_, err = tx.ExecContext(ctx, settleAttempt, encoded, true, execution.ID)
		return err
	})
}

// exitedExecution finds the execution that a proof names in its own Realm.
func exitedExecution(ctx context.Context, tx Reader, proof framehost.ExitProof) (framehost.Attempt, error) {
	var row protectedRecord
	execution, err := row.attempt(tx.QueryRowContext(ctx, attemptByID, proof.AttemptID))
	if errors.Is(err, sql.ErrNoRows) || err == nil && execution.Attempt.Realm != proof.Realm {
		return framehost.Attempt{}, framehost.ErrStaleBinding
	}
	return execution.Attempt, err
}

func requireUse(ctx context.Context, tx Reader, executionID, useID string) error {
	var row protectedRecord
	use, err := row.use(tx.QueryRowContext(ctx, useByID, useID))
	if errors.Is(err, sql.ErrNoRows) || err == nil && use.Approval.ExecutionID != executionID {
		return framehost.ErrStaleBinding
	}
	return err
}

const openUsesOfExecution = useRecords + ` WHERE execution_id=? AND proof IS NULL`

// coveredUses names the open Uses that an exit settles. Following the parents
// of any Use ends at the empty name, which therefore stands for the execution.
func coveredUses(ctx context.Context, tx Reader, executionID, useID string) ([]string, error) {
	parents := make(map[string]string)
	if err := visitRecords(ctx, tx, openUsesOfExecution, (*protectedRecord).use, func(record UseRecord) {
		parents[record.Approval.ID] = record.Approval.ParentID
	}, executionID); err != nil {
		return nil, err
	}
	return slices.DeleteFunc(slices.Collect(maps.Keys(parents)), func(id string) bool {
		for id != useID && id != "" {
			id = parents[id]
		}
		return id != useID
	}), nil
}
