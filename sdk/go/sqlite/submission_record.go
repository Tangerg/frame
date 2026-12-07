package sqlite

import (
	"context"
	"database/sql"
	"errors"

	framehost "github.com/Tangerg/frame/sdk/go/host"
	"github.com/Tangerg/frame/sdk/go/value"
)

type submissionScanner interface{ Scan(...any) error }

type submissionRecord struct {
	sequence uint64
	digest   value.Digest
	request  []byte
	state    submissionState
	evidence []byte
}

func (r submissionRecord) settlement(id SubmissionID) (Settlement, error) {
	state, err := r.state.settlement()
	if r.sequence == 0 || len(r.request) == 0 || r.digest != value.Hash(r.request) || state != framehost.Committed && r.evidence != nil {
		err = errors.Join(err, ErrIndeterminate, errors.New("sqlite: invalid stored submission evidence"))
	}
	if err != nil {
		return Settlement{}, err
	}
	id.Sequence = r.sequence
	return Settlement{ID: id, State: state, Digest: r.digest, Evidence: r.evidence, Synchronized: r.state.synchronized()}, nil
}

func (o Owner) scanSubmission(row submissionScanner) (Settlement, []byte, error) {
	var record submissionRecord
	if err := row.Scan(&record.sequence, &record.digest, &record.request, &record.state, &record.evidence); err != nil {
		if errors.Is(err, sql.ErrNoRows) || errors.Is(err, value.ErrInvalidDigest) {
			err = o.corruptSubmission(err)
		}
		return Settlement{}, nil, err
	}
	result, err := record.settlement(SubmissionID{Store: o.store.id, Owner: o.id})
	if err != nil {
		err = o.corruptSubmission(err)
	}
	return result, record.request, err
}

type submissionRange struct {
	issued    uint64
	compacted uint64
	count     uint64
}

var errIncompleteRetainedEvidence = errors.New("sqlite: incomplete retained submission evidence")

const submissionWatermarks = `next_sequence,compacted_through,retained_submissions`

func (r submissionRange) require(sequence uint64) error {
	if sequence <= r.compacted {
		return ErrEvidenceExpired
	}
	if sequence > r.issued {
		return ErrUnknownSubmission
	}
	return nil
}

func (r submissionRange) matchesEndpoints(first, last uint64) bool {
	// Unique integer keys fill the retained interval when its count and both
	// endpoints agree with the original issuance and compaction watermarks.
	if r.count == 0 {
		return first == 0 && last == 0
	}
	return first == r.compacted+1 && last == r.issued
}

func (o Owner) readSubmissionRange(ctx context.Context, tx Reader) (submissionRange, error) {
	var issued, compacted, count int64
	err := tx.QueryRowContext(ctx, `SELECT `+submissionWatermarks+` FROM frame_owners WHERE id=?`, o.id).Scan(&issued, &compacted, &count)
	return o.checkSubmissionRange(issued, compacted, count, err)
}

func (o Owner) checkSubmissionRange(issued, compacted, count int64, err error) (submissionRange, error) {
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			err = o.corruptSubmission(err)
		}
		return submissionRange{}, err
	}
	if compacted < 0 || issued < compacted {
		return submissionRange{}, o.corruptSubmission(errors.New("sqlite: invalid submission watermarks"))
	}
	if count != issued-compacted {
		return submissionRange{}, o.corruptSubmission(errIncompleteRetainedEvidence)
	}
	return submissionRange{issued: uint64(issued), compacted: uint64(compacted), count: uint64(count)}, nil
}

func (o Owner) readSubmission(ctx context.Context, tx Reader, id SubmissionID) (Settlement, []byte, error) {
	retained, err := o.readSubmissionRange(ctx, tx)
	if err != nil {
		return Settlement{}, nil, err
	}
	if err := retained.require(id.Sequence); err != nil {
		return Settlement{}, nil, err
	}
	return o.scanSubmission(tx.QueryRowContext(ctx, `SELECT sequence,digest,request,state,evidence FROM frame_submissions WHERE owner_id=? AND sequence=?`, o.id, id.Sequence))
}

func (o Owner) retainedSubmissions(ctx context.Context, tx Reader) (uint64, error) {
	var issued, compacted, count int64
	var first, last uint64
	err := tx.QueryRowContext(ctx, `SELECT `+submissionWatermarks+`,
		COALESCE((SELECT sequence FROM frame_submissions WHERE owner_id=frame_owners.id ORDER BY sequence LIMIT 1),0),
		COALESCE((SELECT sequence FROM frame_submissions WHERE owner_id=frame_owners.id ORDER BY sequence DESC LIMIT 1),0)
		FROM frame_owners WHERE id=?`, o.id).Scan(&issued, &compacted, &count, &first, &last)
	retained, err := o.checkSubmissionRange(issued, compacted, count, err)
	if err != nil {
		return 0, err
	}
	if !retained.matchesEndpoints(first, last) {
		return 0, o.corruptSubmission(errIncompleteRetainedEvidence)
	}
	return retained.count, nil
}

type submissionLedger struct {
	submissionRange
	synchronizedThrough uint64
}

func (o Owner) pendingSubmissions(ctx context.Context, tx Reader) ([]Settlement, error) {
	var pending []Settlement
	if _, err := o.scanLedger(ctx, tx, &pending); err != nil {
		return nil, err
	}
	return pending, nil
}

// All rows prove the retained sequence and the original request digests.
// Only pending settlements have evidence to deliver during recovery.
func (o Owner) scanLedger(ctx context.Context, tx Reader, pending *[]Settlement) (submissionLedger, error) {
	retained, err := o.readSubmissionRange(ctx, tx)
	if err != nil {
		return submissionLedger{}, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT sequence,digest,request,state,
		CASE WHEN state=? THEN NULL ELSE evidence END
		FROM frame_submissions WHERE owner_id=? ORDER BY sequence`, submissionCommittedSynchronized, o.id)
	if err != nil {
		return submissionLedger{}, err
	}
	defer rows.Close()
	ledger := submissionLedger{submissionRange: retained, synchronizedThrough: retained.issued}
	var count, first, last uint64
	for rows.Next() {
		record, _, err := o.scanSubmission(rows)
		if err != nil {
			return submissionLedger{}, err
		}
		last = record.ID.Sequence
		if count == 0 {
			first = last
		}
		count++
		if !record.Synchronized {
			ledger.synchronizedThrough = min(ledger.synchronizedThrough, last-1)
			if pending != nil {
				*pending = append(*pending, record)
			}
		}
	}
	if err := rows.Err(); err != nil {
		return submissionLedger{}, err
	}
	if count != retained.count || !retained.matchesEndpoints(first, last) {
		return submissionLedger{}, o.corruptSubmission(errIncompleteRetainedEvidence)
	}
	return ledger, nil
}

func (o Owner) corruptSubmission(err error) error {
	if !errors.Is(err, ErrIndeterminate) {
		err = errors.Join(ErrIndeterminate, err)
	}
	o.store.admission.RequireRecovery(err)
	return err
}
