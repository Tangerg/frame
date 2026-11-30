package sqlite

import "context"

func (o Owner) Compact(ctx context.Context, through uint64) error {
	if err := o.validate(); err != nil {
		return err
	}
	return o.store.admission.Maintenance(ctx, func(ctx context.Context) error { return o.compact(ctx, &through) })
}

// CompactSettled reclaims only the contiguous prefix whose original owners
// confirmed synchronization and whose evidence is no longer retained.
func (o Owner) CompactSettled(ctx context.Context) error {
	if err := o.validate(); err != nil {
		return err
	}
	return o.store.admission.Maintenance(ctx, func(ctx context.Context) error { return o.compact(ctx, nil) })
}

func (o Owner) CompactSettledUnder(ctx context.Context) error {
	if err := o.validate(); err != nil {
		return err
	}
	if err := o.store.admission.CheckAdmitted(ctx); err != nil {
		return err
	}
	return o.compact(ctx, nil)
}

func (o Owner) compact(ctx context.Context, requestedThrough *uint64) error {
	return o.store.transaction(ctx, func(tx Executor) error {
		ledger, err := o.readLedger(ctx, tx)
		if err != nil {
			return err
		}
		if requestedThrough != nil && (*requestedThrough < ledger.bounds.compacted || *requestedThrough > ledger.bounds.issued) {
			return ErrUnknownSubmission
		}
		var unheldThrough uint64
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MIN(sequence)-1,?) FROM frame_evidence_references WHERE owner_id=?`, ledger.bounds.issued, o.id).Scan(&unheldThrough); err != nil {
			return err
		}
		through := min(ledger.synchronizedThrough(), unheldThrough)
		if requestedThrough != nil {
			if *requestedThrough > through {
				return ErrUnsettled
			}
			through = *requestedThrough
		}
		if through == ledger.bounds.compacted {
			return nil
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM frame_submissions WHERE owner_id=? AND sequence<=?`, o.id, through); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE frame_owners SET compacted_through=? WHERE id=?`, through, o.id)
		return err
	})
}
