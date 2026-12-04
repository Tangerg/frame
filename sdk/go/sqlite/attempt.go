package sqlite

import (
	"bytes"
	"context"
	"database/sql"
	json "encoding/json/v2"
	"errors"
	"slices"

	"github.com/Tangerg/frame/sdk/go"
	framehost "github.com/Tangerg/frame/sdk/go/host"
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

const attemptRecords = `SELECT id,request,request_digest,proof,acknowledged FROM frame_attempts`
const attemptByID = attemptRecords + ` WHERE id=?`

func (s *storeAuthority) Attempts(ctx context.Context) ([]framehost.AttemptRecord, error) {
	return readRecords(ctx, s, attemptRecords+" ORDER BY id", (*protectedRecord).attempt)
}
func (s *storeAuthority) PendingAttempts(ctx context.Context) ([]framehost.AttemptRecord, error) {
	records, err := s.Attempts(ctx)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(records, func(record framehost.AttemptRecord) bool { return !record.State().Pending() }), nil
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

// ExecutionDependencies is deliberately separate from business Held queries.
// A Ready idle instance may be retired first; its protection remains here until
// actual exit is confirmed, including attempts with an unknown creation result.
func (s *storeAuthority) ExecutionDependencies(ctx context.Context) ([]framehost.ReleaseRef, error) {
	var dependencies []framehost.ReleaseRef
	err := s.Read(ctx, func(tx Reader) error {
		protection, err := readProtectionSnapshot(ctx, tx)
		if err != nil {
			return err
		}
		dependencies = protection.dependencies()
		return nil
	})
	if err != nil {
		return nil, err
	}
	return dependencies, nil
}

func (s *storeAuthority) ReleaseAttempt(ctx context.Context, proof framehost.ExitProof) error {
	return s.recordRelease(ctx, proof, framehost.AttemptReleased, nil)
}

// SettleAttempt joins a completed approval whose acknowledgement may be lost.
// The caller must own the original exit or non-dispatch evidence. Its writer
// barrier proves absence, and the exact request prevents settling another attempt.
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
	return s.recordRelease(ctx, proof, framehost.AttemptReleased, original)
}

// AcceptExit commits the original proof before its runner may reclaim capacity.
// Recovery retains the outstanding acknowledgement across either process crashing.
func (s *storeAuthority) AcceptExit(ctx context.Context, proof framehost.ExitProof) error {
	return s.recordRelease(ctx, proof, framehost.AttemptHandoff, nil)
}

func (s *storeAuthority) recordRelease(ctx context.Context, proof framehost.ExitProof, target framehost.AttemptState, original []byte) error {
	if !proof.Valid() {
		return frame.ErrInvalid
	}
	encoded, err := json.Marshal(proof)
	if err != nil {
		return err
	}
	release := attemptRelease{proof: proof, encoded: encoded, target: target, original: original}
	return s.admission.Maintenance(ctx, func(ctx context.Context) error {
		_, err := s.protectionTransaction(ctx, func(tx Executor) error { return release.apply(ctx, tx) })
		return err
	})
}

// attemptRelease advances one attempt by its exact proof. A nil original
// addresses the attempt by ID alone; otherwise only those request bytes may.
type attemptRelease struct {
	proof    framehost.ExitProof
	encoded  []byte
	target   framehost.AttemptState
	original []byte
}

func (r attemptRelease) apply(ctx context.Context, tx Executor) error {
	var row protectedRecord
	record, err := row.attempt(tx.QueryRowContext(ctx, attemptByID, r.proof.AttemptID))
	if errors.Is(err, sql.ErrNoRows) && r.original != nil {
		return nil
	}
	if err != nil {
		return err
	}
	if r.original != nil && !bytes.Equal(row.request, r.original) {
		return ErrConflict
	}
	if !r.proof.Proves(record.Attempt.ID, record.Attempt.Realm) {
		return ErrConflict
	}
	if record.Proof == nil {
		_, err = tx.ExecContext(ctx, `UPDATE frame_attempts SET proof=?,acknowledged=? WHERE id=?`, r.encoded, r.target == framehost.AttemptReleased, r.proof.AttemptID)
		return err
	}
	if !bytes.Equal(row.proof.V, r.encoded) {
		return ErrConflict
	}
	if r.target == framehost.AttemptHandoff || record.Acknowledged {
		return nil
	}
	_, err = tx.ExecContext(ctx, `UPDATE frame_attempts SET acknowledged=1 WHERE id=?`, r.proof.AttemptID)
	return err
}

// RecordExitProof records a verified subordinate exit without releasing the
// enclosing attempt. The driver owns scope validation; an acknowledgement can
// be repeated only for these exact original bytes.
func (s *storeAuthority) RecordExitProof(ctx context.Context, attemptID, scope, proofID string, evidence []byte) error {
	if !frame.ValidName(attemptID) || !frame.ValidName(scope) || !frame.ValidName(proofID) {
		return frame.ErrInvalid
	}
	if !framehost.ValidExitEvidence(evidence) {
		return frame.ErrInvalid
	}
	evidence = bytes.Clone(evidence)
	return s.admission.Maintenance(ctx, func(ctx context.Context) error {
		_, err := s.protectionTransaction(ctx, func(tx Executor) error {
			return recordOnce(func() (bool, error) {
				var prior []byte
				var priorID, priorScope string
				err := tx.QueryRowContext(ctx, `SELECT scope,proof_id,evidence FROM frame_exit_proofs WHERE attempt_id=? AND (proof_id=? OR scope=?)`, attemptID, proofID, scope).Scan(&priorScope, &priorID, &prior)
				return priorID == proofID && priorScope == scope && bytes.Equal(prior, evidence), err
			}, func() error {
				_, err := tx.ExecContext(ctx, `INSERT INTO frame_exit_proofs VALUES(?,?,?,?)`, attemptID, scope, proofID, evidence)
				return err
			})
		})
		return err
	})
}

func (s *storeAuthority) ExitProof(ctx context.Context, attemptID, proofID string) ([]byte, error) {
	var evidence []byte
	err := s.Read(ctx, func(tx Reader) error {
		return tx.QueryRowContext(ctx, `SELECT evidence FROM frame_exit_proofs WHERE attempt_id=? AND proof_id=?`, attemptID, proofID).Scan(&evidence)
	})
	return evidence, err
}
