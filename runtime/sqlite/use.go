package sqlite

import (
	"bytes"
	"context"
	"database/sql"
	json "encoding/json/v2"
	"errors"

	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/sdk/go"
	"github.com/Tangerg/frame/sdk/go/value"
)

func (s *storeAuthority) ApproveUse(ctx context.Context, approval framehost.UseApproval) (framehost.CommitState, error) {
	if err := s.admission.CheckAdmitted(ctx); err != nil {
		return framehost.NotCommitted, err
	}
	encoded, err := s.localUseRequest(approval)
	if err != nil {
		return framehost.NotCommitted, err
	}
	return recordProtection(ctx, s, useByID, approval.ID, encoded, (*protectedRecord).use, func(tx Executor) error {
		return insertUse(ctx, tx, approval, encoded)
	})
}

func (s *storeAuthority) localUseRequest(approval framehost.UseApproval) ([]byte, error) {
	if err := approval.Validate(); err != nil {
		return nil, err
	}
	if approval.Epoch != s.epoch {
		return nil, framehost.ErrFenced
	}
	return json.Marshal(approval)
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
		original := parent.Approval
		if original.Epoch != approval.Epoch || original.ExecutionID != approval.ExecutionID || original.Realm != approval.Realm ||
			original.Scope != approval.Scope || original.ScopeGeneration != approval.ScopeGeneration {
			return ErrConflict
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
	return p.Realm.Proves(approval.ExecutionID, string(approval.Realm))
}

const useRecords = `SELECT frame_use_approvals.id,request,request_digest,proof FROM frame_use_approvals`
const useByID = useRecords + ` WHERE id=?`
const orderedUses = useRecords + ` ORDER BY id`

func (s *storeAuthority) Uses(ctx context.Context) ([]UseRecord, error) {
	return readRecords(ctx, s, orderedUses, (*protectedRecord).use)
}
func (s *storeAuthority) Use(ctx context.Context, id string) (UseRecord, error) {
	return readRecord(ctx, s, useByID, (*protectedRecord).use, id)
}

// UnsettledUses reads the Uses this execution still owes. Settled ones only
// accumulate, so a long-lived execution never pays for its history again.
func (s *storeAuthority) UnsettledUses(ctx context.Context, executionID string) ([]UseRecord, error) {
	return readRecords(ctx, s, useRecords+` WHERE execution_id=? AND proof IS NULL ORDER BY id`, (*protectedRecord).use, executionID)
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

func (s *storeAuthority) SettleUse(ctx context.Context, approval framehost.UseApproval, proof frame.ReleaseProof) error {
	if proof.CloseID == 0 {
		return frame.ErrInvalid
	}
	original, err := s.localUseRequest(approval)
	if err != nil {
		return err
	}
	return s.recordUseRelease(ctx, approval.ID, UseProof{Host: &proof}, original)
}

// ReleaseRealmUse settles an original delegated use after Host reconstruction.
// The trusted bridge verifies the actual Realm proof; it cannot release another
// execution which merely shares the Realm or installation scope.
func (s *storeAuthority) ReleaseRealmUse(ctx context.Context, id string, proof framehost.ExitProof) error {
	if !frame.ValidName(id) || !proof.Valid() {
		return frame.ErrInvalid
	}
	return s.recordUseRelease(ctx, id, UseProof{Realm: &proof}, nil)
}

func (s *storeAuthority) recordUseRelease(ctx context.Context, id string, proof UseProof, original []byte) error {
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
			if original != nil && errors.Is(err, sql.ErrNoRows) {
				return nil
			}
			if err != nil {
				return err
			}
			if original != nil && !bytes.Equal(row.request, original) {
				return ErrConflict
			}
			approval := record.Approval
			if proof.Realm != nil && (approval.Epoch >= s.epoch || !proof.proves(approval)) {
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
