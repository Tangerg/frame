package sqlite

import (
	"context"
	json "encoding/json/v2"
	"errors"
	"fmt"

	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

// RecordAttempt stores attempt. It must succeed before the execution may start
// anything. Repeating the same attempt confirms it. Unless the result is
// NotCommitted, the attempt needs SettleAttempt even after an error.
func (s *storeAuthority) RecordAttempt(ctx context.Context, attempt framehost.Attempt) (framehost.CommitState, error) {
	if err := attempt.Validate(); err != nil {
		return framehost.NotCommitted, err
	}
	if err := s.admitEpoch(attempt.Epoch); err != nil {
		return framehost.NotCommitted, err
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
	_, err := tx.ExecContext(ctx, `INSERT INTO frame_attempts(id,request,request_digest) VALUES(?,?,?)`, attempt.ID, encoded, framevalue.Hash(encoded))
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

func (r *protectedRecord) attempt(row rowScanner) (record framehost.AttemptRecord, err error) {
	if err := r.scan(row, &record.Acknowledged); err != nil {
		return record, err
	}
	defer func() { err = corruptProtection(r.id, err) }()
	if err := json.Unmarshal(r.request, &record.Attempt, json.RejectUnknownMembers(true)); err != nil {
		return record, err
	}
	if err := record.Attempt.Validate(); err != nil {
		return record, err
	}
	if record.Attempt.ID != r.id {
		return record, fmt.Errorf("the request belongs to attempt %s", record.Attempt.ID)
	}
	if !r.proof.Valid {
		return record, nil
	}
	if err := json.Unmarshal(r.proof.V, &record.Proof, json.RejectUnknownMembers(true)); err != nil {
		return record, err
	}
	if !record.ExitProven() {
		return record, errors.New("the proof does not belong to it")
	}
	return record, nil
}

const settleAttempt = `UPDATE frame_attempts SET proof=coalesce(proof,?),acknowledged=max(acknowledged,?) WHERE id=?`

// SettleAttempt ends the protection of attempt with the proof that its
// execution has exited or never started. An attempt that was never stored
// needs none.
func (s *storeAuthority) SettleAttempt(ctx context.Context, attempt framehost.Attempt, proof framehost.ExitProof) error {
	if err := attempt.Validate(); err != nil {
		return err
	}
	if !proof.Proves(attempt.ID, attempt.Realm) {
		return fmt.Errorf("%w: the proof does not show that attempt %s has exited", frame.ErrInvalid, attempt.ID)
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

// AcceptExit stores the proof of an exit before its runner is told that the
// exit is known. The attempt stays pending until SettleAttempt, so the reply
// that is still owed survives a crash of either process.
func (s *storeAuthority) AcceptExit(ctx context.Context, proof framehost.ExitProof) error {
	if err := completeProof(proof); err != nil {
		return err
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
