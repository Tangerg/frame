package sqlite

import (
	"context"
	"database/sql"
	"errors"

	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/sdk/go/value"
)

var errIncompleteRetainedEvidence = errors.New("sqlite: incomplete retained submission evidence")

// scanSubmission reads one retained submission and its original request. The
// schema refuses a record that no transition can write; only the digest tells
// whether the request is still the one that was prepared.
func (o Owner) scanSubmission(row rowScanner) (Settlement, []byte, error) {
	settlement := Settlement{ID: SubmissionID{Store: o.store.id, Owner: o.id}}
	var digest string
	var request []byte
	var state submissionState
	err := row.Scan(&settlement.ID.Sequence, &digest, &request, &state, &settlement.Evidence)
	if errors.Is(err, sql.ErrNoRows) {
		return Settlement{}, nil, o.corruptSubmission(errIncompleteRetainedEvidence)
	}
	if err != nil {
		return Settlement{}, nil, err
	}
	settlement.Digest = value.Hash(request)
	if digest != settlement.Digest.String() {
		return Settlement{}, nil, o.corruptSubmission(errors.New("sqlite: stored submission request differs from its digest"))
	}
	settlement.State = state.settlement()
	return settlement, request, nil
}

// Submissions are issued in sequence and compacted from the front. The two
// watermarks therefore name every retained one, and a matching number of rows
// proves that none is lost.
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

// scanLedger proves that every retained submission is present with its original
// request. It leaves their evidence unread, which can be as large.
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
		return submissionLedger{}, o.corruptSubmission(errIncompleteRetainedEvidence)
	}
	return ledger, nil
}

func (o Owner) corruptSubmission(cause error) error {
	err := errors.Join(ErrIndeterminate, cause)
	o.store.admission.RequireRecovery(err)
	return err
}
