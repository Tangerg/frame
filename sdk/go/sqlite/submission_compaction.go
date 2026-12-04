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
		_, err := o.compactIn(ctx, tx, requestedThrough)
		return err
	})
}

func (o Owner) compactIn(ctx context.Context, tx Executor, requestedThrough *uint64) (uint64, error) {
	ledger, err := o.scanLedger(ctx, tx, nil)
	if err != nil {
		return 0, err
	}
	if requestedThrough != nil && (*requestedThrough < ledger.compacted || *requestedThrough > ledger.issued) {
		return 0, ErrUnknownSubmission
	}
	var unheldThrough uint64
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MIN(sequence)-1,?) FROM frame_evidence_references WHERE owner_id=?`, ledger.issued, o.id).Scan(&unheldThrough); err != nil {
		return 0, err
	}
	through := min(ledger.synchronizedThrough, unheldThrough)
	if requestedThrough != nil {
		if *requestedThrough > through {
			return 0, ErrUnsettled
		}
		through = *requestedThrough
	}
	if through == ledger.compacted {
		return 0, nil
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM frame_submissions WHERE owner_id=? AND sequence<=?`, o.id, through); err != nil {
		return 0, err
	}
	_, err = tx.ExecContext(ctx, `UPDATE frame_owners SET compacted_through=? WHERE id=?`, through, o.id)
	return through - ledger.compacted, err
}
