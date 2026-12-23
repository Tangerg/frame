package sqlite

import (
	"context"
	json "encoding/json/v2"
	"errors"

	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/sdk/go"
	"github.com/Tangerg/frame/sdk/go/value"
)

// RecordAttempt must complete before the runner or Realm can create anything.
// Reusing its identity never authorizes a second creation or a wider binding.
// A failed acknowledgement retains the original cleanup obligation unless the
// returned conclusion is NotCommitted; callers must not retry creation.
func (s *storeAuthority) RecordAttempt(ctx context.Context, attempt framehost.Attempt) (framehost.CommitState, error) {
	if err := attempt.Validate(); err != nil {
		return framehost.NotCommitted, err
	}
	if attempt.Epoch != s.epoch {
		return framehost.NotCommitted, framehost.ErrFenced
	}
	encoded, err := json.Marshal(attempt)
	if err != nil {
		return framehost.NotCommitted, err
	}
	state := framehost.NotCommitted
	err = s.admission.Admit(ctx, func(ctx context.Context) error {
		var err error
		state, err = recordProtection(ctx, s, attemptByID, attempt.ID, encoded, (*protectedRecord).attempt, func(tx Executor) error {
			return insertAttempt(ctx, tx, attempt, encoded)
		})
		return err
	})
	return state, err
}

func insertAttempt(ctx context.Context, tx Executor, attempt framehost.Attempt, encoded []byte) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO frame_attempts(id,request,request_digest) VALUES(?,?,?)`, attempt.ID, encoded, value.Hash(encoded))
	return err
}

const attemptRecords = `SELECT frame_attempts.id,request,request_digest,proof,acknowledged FROM frame_attempts`
const attemptByID = attemptRecords + ` WHERE id=?`
const orderedAttempts = attemptRecords + ` ORDER BY id`
const pendingAttempts = attemptRecords + ` WHERE acknowledged=0 ORDER BY id`

func (s *storeAuthority) Attempts(ctx context.Context) ([]framehost.AttemptRecord, error) {
	return readRecords(ctx, s, orderedAttempts, (*protectedRecord).attempt)
}
func (s *storeAuthority) PendingAttempts(ctx context.Context) ([]framehost.AttemptRecord, error) {
	return readRecords(ctx, s, pendingAttempts, (*protectedRecord).attempt)
}
func (s *storeAuthority) Attempt(ctx context.Context, id string) (framehost.AttemptRecord, error) {
	return readRecord(ctx, s, attemptByID, (*protectedRecord).attempt, id)
}

// attempt decodes this row as an attempt; any inconsistency is corruption.
func (r *protectedRecord) attempt(row rowScanner) (record framehost.AttemptRecord, err error) {
	var acknowledged int
	if err := r.scan(row, &acknowledged); err != nil {
		return record, err
	}
	defer func() { err = corruptProtection(err) }()
	if acknowledged != 0 && (acknowledged != 1 || !r.proof.Valid) {
		return record, errors.New("sqlite: invalid stored exit acknowledgement")
	}
	if err := json.Unmarshal(r.request, &record.Attempt, json.RejectUnknownMembers(true)); err != nil {
		return record, err
	}
	if err := record.Attempt.Validate(); err != nil {
		return record, err
	}
	if record.Attempt.ID != r.id {
		return record, errors.New("sqlite: execution attempt identity mismatch")
	}
	if !r.proof.Valid {
		return record, nil
	}
	record.Acknowledged = acknowledged == 1
	if err := json.Unmarshal(r.proof.V, &record.Proof, json.RejectUnknownMembers(true)); err != nil {
		return record, err
	}
	if !record.ExitProven() {
		return record, errors.New("sqlite: invalid stored exit proof")
	}
	return record, nil
}

// An attempt exits once, so its first proof stands and a later one can only
// complete its handoff.
const settleAttempt = `UPDATE frame_attempts SET proof=coalesce(proof,?),acknowledged=max(acknowledged,?) WHERE id=?`

// SettleAttempt ends the protection of exactly this request. The caller owns the
// evidence that the execution exited or was never dispatched.
func (s *storeAuthority) SettleAttempt(ctx context.Context, attempt framehost.Attempt, proof framehost.ExitProof) error {
	if err := attempt.Validate(); err != nil {
		return err
	}
	if !proof.Proves(attempt.ID, attempt.Realm) {
		return ErrConflict
	}
	original, err := json.Marshal(attempt)
	if err != nil {
		return err
	}
	encoded, err := json.Marshal(proof)
	if err != nil {
		return err
	}
	return settleProtection(ctx, s, attemptByID, attempt.ID, original, (*protectedRecord).attempt, func(ctx context.Context, tx Executor) error {
		_, err := tx.ExecContext(ctx, settleAttempt, encoded, true, attempt.ID)
		return err
	})
}

// AcceptExit stores a proof before its runner learns that the exit is known. The
// attempt stays pending until it is settled, so the acknowledgement that is still
// owed survives a crash of either process.
func (s *storeAuthority) AcceptExit(ctx context.Context, proof framehost.ExitProof) error {
	if !proof.Valid() {
		return frame.ErrInvalid
	}
	encoded, err := json.Marshal(proof)
	if err != nil {
		return err
	}
	return s.releaseProtection(ctx, func(ctx context.Context, tx Executor) error {
		execution, err := exitedExecution(ctx, tx, proof)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, settleAttempt, encoded, false, execution.ID)
		return err
	})
}
