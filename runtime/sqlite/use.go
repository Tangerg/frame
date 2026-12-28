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
	if err := s.admitEpoch(approval.Epoch); err != nil {
		return nil, err
	}
	return json.Marshal(approval)
}

func insertUse(ctx context.Context, tx Executor, approval framehost.UseApproval, encoded []byte) error {
	if approval.ParentID != "" {
		var row protectedRecord
		parent, err := row.use(tx.QueryRowContext(ctx, useByID, approval.ParentID))
		if err != nil {
			return fmt.Errorf("sqlite: the parent Use %s: %w", approval.ParentID, err)
		}
		if parent.Released() {
			return fmt.Errorf("%w: the parent Use %s is released", frame.ErrClosed, approval.ParentID)
		}
		original := parent.Approval
		if original.Epoch != approval.Epoch || original.ExecutionID != approval.ExecutionID || original.Realm != approval.Realm ||
			original.Scope != approval.Scope || original.ScopeGeneration != approval.ScopeGeneration {
			return fmt.Errorf("%w: the parent Use %s belongs to another epoch, execution, Realm or scope", frame.ErrInvalid, approval.ParentID)
		}
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO frame_use_approvals(id,request,request_digest) VALUES(?,?,?)`, approval.ID, encoded, framevalue.Hash(encoded))
	return err
}

// UseRecord is one stored approval. Proof is nil until the Use is released.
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

func (r *protectedRecord) use(row rowScanner) (record UseRecord, err error) {
	if err := r.scan(row); err != nil {
		return record, err
	}
	defer func() { err = corruptProtection(r.id, err) }()
	if err := json.Unmarshal(r.request, &record.Approval, json.RejectUnknownMembers(true)); err != nil {
		return record, err
	}
	if err := record.Approval.Validate(); err != nil {
		return record, err
	}
	if record.Approval.ID != r.id {
		return record, fmt.Errorf("the request belongs to the Use %s", record.Approval.ID)
	}
	if !r.proof.Valid {
		return record, nil
	}
	var proof UseProof
	if err := json.Unmarshal(r.proof.V, &proof, json.RejectUnknownMembers(true)); err != nil {
		return record, err
	}
	if !proof.proves(record.Approval) {
		return record, errors.New("the proof does not belong to it")
	}
	record.Proof = &proof
	return record, nil
}

const settleUse = `UPDATE frame_use_approvals SET proof=coalesce(proof,?) WHERE id=?`

func (s *storeAuthority) SettleUse(ctx context.Context, approval framehost.UseApproval, proof frame.ReleaseProof) error {
	if proof.CloseID == 0 {
		return fmt.Errorf("%w: the proof of a release has no CloseID", frame.ErrInvalid)
	}
	original, err := s.localUseRequest(approval)
	if err != nil {
		return err
	}
	encoded, err := json.Marshal(UseProof{Host: &proof})
	if err != nil {
		return err
	}
	return settleProtection(ctx, s, useByID, approval.ID, original, (*protectedRecord).use, func(ctx context.Context, tx Executor) error {
		_, err := tx.ExecContext(ctx, settleUse, encoded, approval.ID)
		return err
	})
}
