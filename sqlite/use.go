package sqlite

import (
	"bytes"
	"context"
	"database/sql"
	json "encoding/json/v2"
	"errors"

	"github.com/Tangerg/frame"
	framehost "github.com/Tangerg/frame/host"
	"github.com/Tangerg/frame/value"
)

func (s *storeAuthority) ApproveUse(ctx context.Context, approval framehost.UseApproval) (framehost.CommitState, error) {
	if err := s.admission.CheckAdmitted(ctx); err != nil {
		return framehost.NotCommitted, err
	}
	if err := approval.Validate(); err != nil {
		return framehost.NotCommitted, err
	}
	if approval.Epoch != s.epoch {
		return framehost.NotCommitted, framehost.ErrFenced
	}
	encoded, err := json.Marshal(approval)
	if err != nil {
		return framehost.NotCommitted, err
	}
	return recordProtection(ctx, s, useByID, approval.ID, encoded, (*protectedRecord).use, func(tx Executor) error {
		return insertUse(ctx, tx, approval, encoded)
	})
}

func insertUse(ctx context.Context, tx Executor, approval framehost.UseApproval, encoded []byte) error {
	if approval.ParentID != "" {
		var row protectedRecord
		parent, err := row.use(tx.QueryRowContext(ctx, useByID, approval.ParentID))
		if err != nil {
			return err
		}
		if parent.Released() {
			return frame.ErrClosed
		}
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO frame_use_approvals(id,request,request_digest) VALUES(?,?,?)`, approval.ID, encoded, value.Hash(encoded))
	return err
}

// UseRecord is one stored approval. Its release proof is present exactly when
// the approval has been released.
type UseRecord struct {
	Approval framehost.UseApproval
	Proof    *UseProof
}

func (r UseRecord) Released() bool { return r.Proof != nil }

type UseProof struct {
	Host  *frame.ReleaseProof  `json:"host,omitempty"`
	Realm *framehost.ExitProof `json:"realm,omitempty"`
}

func (p *UseProof) proves(approval framehost.UseApproval) bool {
	if p == nil || (p.Host == nil) == (p.Realm == nil) {
		return false
	}
	if p.Host != nil {
		return p.Host.CloseID != 0
	}
	return p.Realm.Proves(approval.ExecutionID) && p.Realm.Realm == string(approval.Realm)
}

const useRecords = `SELECT id,request,request_digest,proof FROM frame_use_approvals`
const useByID = useRecords + ` WHERE id=?`

func (s *storeAuthority) Uses(ctx context.Context) ([]UseRecord, error) {
	return readRecords(ctx, s, useRecords+" ORDER BY id", (*protectedRecord).use)
}
func (s *storeAuthority) Use(ctx context.Context, id string) (UseRecord, error) {
	return readRecord(ctx, s, useByID, (*protectedRecord).use, id)
}
func (s *storeAuthority) ExecutionUses(ctx context.Context, id string) ([]UseRecord, error) {
	return readRecords(ctx, s, useRecords+` WHERE execution_id=? ORDER BY id`, (*protectedRecord).use, id)
}

// use decodes this row as a Use approval; any inconsistency is corruption.
func (r *protectedRecord) use(row rowScanner) (record UseRecord, err error) {
	if err := r.scan(row); err != nil {
		return record, err
	}
	defer func() { err = corruptProtection(err) }()
	if err := json.Unmarshal(r.request, &record.Approval, json.RejectUnknownMembers(true)); err != nil {
		return record, err
	}
	if err := record.Approval.Validate(); err != nil {
		return record, err
	}
	if record.Approval.ID != r.id {
		return record, errors.New("sqlite: execution use identity mismatch")
	}
	if !r.proof.Valid {
		return record, nil
	}
	var proof UseProof
	if err := json.Unmarshal(r.proof.V, &proof, json.RejectUnknownMembers(true)); err != nil {
		return record, err
	}
	if !proof.proves(record.Approval) {
		return record, errors.New("sqlite: released use lacks proof")
	}
	record.Proof = &proof
	return record, nil
}

func (s *storeAuthority) SettleUse(ctx context.Context, id string, proof frame.ReleaseProof) error {
	if !frame.ValidName(id) || proof.CloseID == 0 {
		return frame.ErrInvalid
	}
	return s.recordUseRelease(ctx, id, UseProof{Host: &proof})
}

// ReleaseRealmUse settles an original delegated use after Host reconstruction.
// The trusted bridge verifies the actual Realm proof; it cannot release another
// execution which merely shares the Realm or installation scope.
func (s *storeAuthority) ReleaseRealmUse(ctx context.Context, id string, realm framehost.RealmID, executionID string, proof framehost.ExitProof) error {
	if !frame.ValidName(id) || realm.Validate() != nil || !proof.Proves(executionID) || proof.Realm != string(realm) {
		return frame.ErrInvalid
	}
	return s.recordUseRelease(ctx, id, UseProof{Realm: &proof})
}

func (s *storeAuthority) recordUseRelease(ctx context.Context, id string, proof UseProof) error {
	encoded, err := json.Marshal(proof)
	if err != nil {
		return err
	}
	return s.admission.Maintenance(ctx, func(ctx context.Context) error {
		_, err := s.protectionTransaction(ctx, func(tx Executor) error {
			var row protectedRecord
			record, err := row.use(tx.QueryRowContext(ctx, useByID, id))
			// The original Host has finished its approval. In this write
			// transaction absence is conclusive. Realm recovery needs the row.
			if proof.Host != nil && errors.Is(err, sql.ErrNoRows) {
				return nil
			}
			if err != nil {
				return err
			}
			approval := record.Approval
			if exit := proof.Realm; exit != nil && (approval.Epoch >= s.epoch ||
				approval.ExecutionID != exit.AttemptID || string(approval.Realm) != exit.Realm) {
				return ErrConflict
			}
			if record.Released() {
				if !bytes.Equal(row.proof.V, encoded) {
					return ErrConflict
				}
				return nil
			}
			_, err = tx.ExecContext(ctx, `UPDATE frame_use_approvals SET proof=? WHERE id=?`, encoded, id)
			return err
		})
		return err
	})
}
