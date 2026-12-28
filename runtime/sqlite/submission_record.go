package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	framehost "github.com/Tangerg/frame/runtime/host"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

var errMissingSubmission = errors.New("a stored submission is missing")

func (o Owner) scanSubmission(row rowScanner) (Settlement, []byte, error) {
	settlement := Settlement{ID: SubmissionID{Store: o.store.id, Owner: o.id}}
	var digest string
	var request []byte
	var state submissionState
	err := row.Scan(&settlement.ID.Sequence, &digest, &request, &state, &settlement.Evidence)
	if errors.Is(err, sql.ErrNoRows) {
		return Settlement{}, nil, o.corruptSubmission(errMissingSubmission)
	}
	if err != nil {
		return Settlement{}, nil, err
	}
	settlement.Digest = framevalue.Hash(request)
	if digest != settlement.Digest.String() {
		return Settlement{}, nil, o.corruptSubmission(fmt.Errorf("the stored request of submission %d does not have its digest", settlement.ID.Sequence))
	}
	settlement.State = state.settlement()
	return settlement, request, nil
}

type submissionRange struct {
	issued    uint64
	compacted uint64
}

func (r submissionRange) retained() uint64 { return r.issued - r.compacted }

func (r submissionRange) require(sequence uint64) error {
	if sequence <= r.compacted {
		return ErrEvidenceExpired
	}
	if sequence > r.issued {
		return ErrUnknownSubmission
	}
	return nil
}

func (o Owner) readSubmissionRange(ctx context.Context, tx Reader) (submissionRange, error) {
	var submissions submissionRange
	err := tx.QueryRowContext(ctx, `SELECT issued_through,compacted_through FROM frame_owners WHERE id=?`, o.id).Scan(&submissions.issued, &submissions.compacted)
	return submissions, err
}

func (o Owner) readSubmission(ctx context.Context, tx Reader, id SubmissionID) (Settlement, []byte, error) {
	submissions, err := o.readSubmissionRange(ctx, tx)
	if err != nil {
		return Settlement{}, nil, err
	}
	if err := submissions.require(id.Sequence); err != nil {
		return Settlement{}, nil, err
	}
	return o.scanSubmission(tx.QueryRowContext(ctx, `SELECT sequence,digest,request,state,evidence FROM frame_submissions WHERE owner_id=? AND sequence=?`, o.id, id.Sequence))
}

type submissionLedger struct {
	submissionRange
	settledThrough uint64
}

func (o Owner) scanLedger(ctx context.Context, tx Reader) (submissionLedger, error) {
	submissions, err := o.readSubmissionRange(ctx, tx)
	if err != nil {
		return submissionLedger{}, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT sequence,digest,request,state,NULL FROM frame_submissions WHERE owner_id=?`, o.id)
	if err != nil {
		return submissionLedger{}, err
	}
	defer rows.Close()
	ledger := submissionLedger{submissionRange: submissions, settledThrough: submissions.issued}
	var present uint64
	for rows.Next() {
		settlement, _, err := o.scanSubmission(rows)
		if err != nil {
			return submissionLedger{}, err
		}
		present++
		if settlement.State == framehost.CommitIndeterminate {
			ledger.settledThrough = min(ledger.settledThrough, settlement.ID.Sequence-1)
		}
	}
	if err := rows.Err(); err != nil {
		return submissionLedger{}, err
	}
	if present != submissions.retained() {
		return submissionLedger{}, o.corruptSubmission(errMissingSubmission)
	}
	return ledger, nil
}

func (o Owner) corruptSubmission(cause error) error {
	err := fmt.Errorf("%w: owner %q: %w", ErrIndeterminate, o.id, cause)
	o.store.admission.RequireRecovery(err)
	return err
}
