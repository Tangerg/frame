package sqlite

import (
	"bytes"
	"context"
	"errors"
	"fmt"

	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

type SubmissionID struct {
	Store    string `json:"store"`
	Owner    string `json:"owner"`
	Sequence uint64 `json:"sequence"`
}

type Settlement struct {
	ID       SubmissionID          `json:"id"`
	State    framehost.CommitState `json:"state"`
	Digest   framevalue.Digest     `json:"digest"`
	Evidence []byte                `json:"evidence,omitempty"`
}

// Prepare stores request under a new identity. The identity alone does not
// permit plugin work.
func (o Owner) Prepare(ctx context.Context, request []byte) (id SubmissionID, err error) {
	if err := o.validate(); err != nil {
		return id, err
	}
	err = o.store.admission.Admit(ctx, func(admitted context.Context) error {
		id, err = o.PrepareUnder(admitted, request)
		return err
	})
	return id, err
}

// PrepareUnder is Prepare inside an admission that the caller already holds.
func (o Owner) PrepareUnder(ctx context.Context, request []byte) (SubmissionID, error) {
	if err := o.validate(); err != nil {
		return SubmissionID{}, err
	}
	if err := o.store.admission.CheckAdmitted(ctx); err != nil {
		return SubmissionID{}, err
	}
	if err := o.validateRequest(request); err != nil {
		return SubmissionID{}, err
	}
	id := SubmissionID{Store: o.store.id, Owner: o.id}
	state, err := o.store.transact(ctx, writeTransaction, func(tx *transactionAccess) error {
		submissions, err := o.readSubmissionRange(ctx, tx)
		if err != nil {
			return err
		}
		retained, limit := submissions.retained(), uint64(o.store.maxSubmissions)
		if retained >= limit && o.reclaimOnCapacity {
			reclaimed, err := o.compactIn(ctx, tx, nil)
			if err != nil {
				return err
			}
			retained -= reclaimed
		}
		if retained >= limit {
			return fmt.Errorf("%w: the owner %q keeps %d submissions; MaxSubmissionsPerOwner is %d", frame.ErrCapacity, o.id, retained, limit)
		}
		if err := tx.QueryRowContext(ctx, `UPDATE frame_owners SET issued_through=issued_through+1 WHERE id=? RETURNING issued_through`, o.id).Scan(&id.Sequence); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO frame_submissions(owner_id,sequence,digest,request,state) VALUES(?,?,?,?,?)`, o.id, id.Sequence, framevalue.Hash(request), request, submissionPrepared)
		return err
	}, nil)
	if state == framehost.CommitIndeterminate {
		state, err = o.observePreparation(id, request, err)
	}
	if state != framehost.Committed {
		return SubmissionID{}, err
	}
	return id, nil
}

func (o Owner) observePreparation(id SubmissionID, request []byte, lost error) (framehost.CommitState, error) {
	_, err := o.Settlement(context.Background(), id, request)
	if err == nil {
		return framehost.Committed, nil
	}
	if errors.Is(err, ErrUnknownSubmission) {
		return framehost.NotCommitted, lost
	}
	err = fmt.Errorf("%w: %w; reading it again failed: %w", ErrIndeterminate, lost, err)
	o.store.admission.RequireRecovery(err)
	return framehost.CommitIndeterminate, err
}

// Commit runs mutation at most once for a submission, even when an earlier
// reply was lost, and returns the stored settlement.
func (o Owner) Commit(ctx context.Context, id SubmissionID, request []byte, mutation func(context.Context, Executor) ([]byte, error)) (settlement Settlement, err error) {
	if err := o.validate(); err != nil {
		return settlement, err
	}
	err = o.store.admission.Admit(ctx, func(admitted context.Context) error {
		settlement, err = o.CommitUnder(admitted, id, request, mutation)
		return err
	})
	return settlement, err
}

// CommitUnder is Commit inside an admission that the caller already holds.
func (o Owner) CommitUnder(ctx context.Context, id SubmissionID, request []byte, mutation func(context.Context, Executor) ([]byte, error)) (Settlement, error) {
	if err := o.validate(); err != nil {
		return Settlement{}, err
	}
	if err := o.store.admission.CheckAdmitted(ctx); err != nil {
		return Settlement{}, err
	}
	if err := o.validateSubmission(id); err != nil {
		return Settlement{}, err
	}
	if mutation == nil {
		return Settlement{}, errors.New("sqlite: Commit needs a mutation")
	}
	if err := o.validateRequest(request); err != nil {
		return Settlement{}, err
	}
	attempt := submissionMutation{owner: o, id: id, request: bytes.Clone(request)}
	err := attempt.execute(ctx, mutation)
	if err != nil {
		err = attempt.resolveFailure(err)
	}
	return attempt.settlement, err
}

type submissionMutation struct {
	owner      Owner
	id         SubmissionID
	request    []byte
	settlement Settlement
	entered    bool
}

func (m *submissionMutation) execute(ctx context.Context, mutate func(context.Context, Executor) ([]byte, error)) error {
	returned := false
	defer func() {
		if !returned && m.entered {
			if _, err := m.owner.settlePrepared(context.Background(), m.id, m.request); err != nil {
				m.owner.store.admission.RequireRecovery(err)
			}
		}
	}()
	err := m.owner.store.transaction(ctx, func(tx *transactionAccess) error {
		original, err := m.owner.readSettlement(ctx, tx, m.id, m.request)
		if err != nil {
			return err
		}
		m.settlement = original
		if original.State != framehost.CommitIndeterminate {
			return nil
		}
		m.entered = true
		var evidence []byte
		err = m.owner.withinSchema(tx, func(grant Executor) error {
			var err error
			evidence, err = mutate(ctx, grant)
			return err
		})
		if err != nil {
			return err
		}
		if err := m.owner.store.admitSize("the evidence of a submission", evidence); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE frame_submissions SET state=?,evidence=? WHERE owner_id=? AND sequence=?`, submissionCommitted, evidence, m.owner.id, m.id.Sequence)
		if err == nil {
			m.settlement.State = framehost.Committed
			m.settlement.Evidence = bytes.Clone(evidence)
		}
		return err
	})
	returned = true
	return err
}

func (m *submissionMutation) resolveFailure(failure error) error {
	if !m.entered {
		m.settlement = Settlement{}
		if errors.Is(failure, ErrIndeterminate) {
			m.owner.store.admission.RequireRecovery(failure)
		}
		return failure
	}
	if errors.Is(failure, ErrIndeterminate) {
		m.owner.store.admission.RequireRecovery(failure)
		m.settlement = Settlement{ID: m.id, Digest: m.settlement.Digest, State: framehost.CommitIndeterminate}
		return failure
	}
	original, err := m.owner.settlePrepared(context.Background(), m.id, m.request)
	if err != nil {
		m.settlement = Settlement{ID: m.id, State: framehost.CommitIndeterminate}
		m.owner.store.admission.RequireRecovery(err)
		return fmt.Errorf("%w: %w; settling the submission failed: %w", ErrIndeterminate, failure, err)
	}
	m.settlement = original
	if original.State == framehost.Committed {
		return nil
	}
	return failure
}

func (o Owner) readSettlement(ctx context.Context, tx Reader, id SubmissionID, request []byte) (Settlement, error) {
	result, stored, err := o.readSubmission(ctx, tx, id)
	if err != nil {
		return Settlement{}, err
	}
	if !bytes.Equal(request, stored) {
		return Settlement{}, ErrConflict
	}
	return result, nil
}

func (o Owner) Settlement(ctx context.Context, id SubmissionID, request []byte) (Settlement, error) {
	if err := o.validateSubmission(id); err != nil {
		return Settlement{}, err
	}
	var result Settlement
	err := o.store.Read(ctx, func(tx Reader) error {
		var err error
		result, err = o.readSettlement(ctx, tx, id, request)
		return err
	})
	if err != nil {
		return Settlement{}, err
	}
	return result, nil
}

// RecoverPrepared marks the submissions that an earlier process left open as
// not committed. It does not end the recovery.
func (o Owner) RecoverPrepared(ctx context.Context) error {
	if err := o.validate(); err != nil {
		return err
	}
	return o.store.admission.Maintenance(ctx, func(ctx context.Context) error {
		return o.store.transaction(ctx, func(tx *transactionAccess) error {
			if _, err := o.scanLedger(ctx, tx); err != nil {
				return err
			}
			_, err := tx.ExecContext(ctx, `UPDATE frame_submissions SET state=? WHERE owner_id=? AND state=?`, submissionNotCommitted, o.id, submissionPrepared)
			return err
		})
	})
}

func (o Owner) RetainEvidence(ctx context.Context, id SubmissionID, holder string) error {
	if err := o.validateSubmission(id); err != nil {
		return err
	}
	if !frame.ValidName(holder) {
		return fmt.Errorf("%w: %.64q is not a valid name for a holder", frame.ErrInvalid, holder)
	}
	return o.store.admission.Admit(ctx, func(ctx context.Context) error {
		return o.store.transaction(ctx, func(tx *transactionAccess) error {
			if _, _, err := o.readSubmission(ctx, tx, id); err != nil {
				return err
			}
			_, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO frame_evidence_references(owner_id,sequence,holder) VALUES(?,?,?)`, o.id, id.Sequence, holder)
			return err
		})
	})
}

func (o Owner) ReleaseEvidence(ctx context.Context, id SubmissionID, holder string) error {
	if err := o.validateSubmission(id); err != nil {
		return err
	}
	return o.store.admission.Maintenance(ctx, func(ctx context.Context) error {
		return o.store.transaction(ctx, func(tx *transactionAccess) error {
			_, err := tx.ExecContext(ctx, `DELETE FROM frame_evidence_references WHERE owner_id=? AND sequence=? AND holder=?`, o.id, id.Sequence, holder)
			return err
		})
	})
}

func (o Owner) validate() error {
	if o.store == nil {
		return fmt.Errorf("%w: the Owner is empty", frame.ErrInvalid)
	}
	return nil
}

func (o Owner) validateSubmission(id SubmissionID) error {
	if err := o.validate(); err != nil {
		return err
	}
	if id.Store != o.store.id || id.Owner != o.id || id.Sequence == 0 {
		return ErrUnknownSubmission
	}
	return nil
}

func (o Owner) validateRequest(request []byte) error {
	if len(request) == 0 {
		return fmt.Errorf("%w: the request of a submission is empty", frame.ErrInvalid)
	}
	return o.store.admitSize("the request of a submission", request)
}

func (o Owner) settlePrepared(ctx context.Context, id SubmissionID, request []byte) (Settlement, error) {
	var result Settlement
	err := o.store.transaction(ctx, func(tx *transactionAccess) error {
		var err error
		result, err = o.readSettlement(ctx, tx, id, request)
		if err != nil || result.State != framehost.CommitIndeterminate {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE frame_submissions SET state=? WHERE owner_id=? AND sequence=?`, submissionNotCommitted, o.id, id.Sequence)
		if err == nil {
			result.State = framehost.NotCommitted
		}
		return err
	})
	if err != nil {
		return Settlement{}, err
	}
	return result, nil
}

// Update changes the application's tables without a submission. apply must
// check that the row is still in the state it expects.
func (o Owner) Update(ctx context.Context, apply func(context.Context, Executor) error) error {
	if err := o.validate(); err != nil {
		return err
	}
	return o.store.admission.Admit(ctx, func(admitted context.Context) error {
		state, err := o.store.transact(admitted, writeTransaction, func(tx *transactionAccess) error {
			return o.withinSchema(tx, func(grant Executor) error { return apply(admitted, grant) })
		}, nil)
		if state == framehost.CommitIndeterminate {
			err = fmt.Errorf("%w: %w", ErrIndeterminate, err)
		}
		if errors.Is(err, ErrIndeterminate) {
			o.store.admission.RequireRecovery(err)
		}
		return err
	})
}
