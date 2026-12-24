package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"maps"
	"slices"

	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/sdk/go"
)

func (s *storeAuthority) CommitInstallation(ctx context.Context, change framehost.InstallationChange) (framehost.CommitState, error) {
	if err := s.admission.CheckAdmitted(ctx); err != nil {
		return framehost.NotCommitted, err
	}
	id, err := changedInstallation(change)
	if err != nil {
		return framehost.NotCommitted, err
	}
	if next := change.After; next != nil {
		if err := next.Release.Validate(); err != nil {
			return framehost.NotCommitted, err
		}
		if err := s.admitSize("the configuration of an installation", next.Configuration); err != nil {
			return framehost.NotCommitted, err
		}
	}
	return s.transact(ctx, writeTransaction, func(tx *transactionAccess) error {
		return s.applyInstallation(ctx, tx, id, change)
	}, s.admission.RequireRecovery)
}

func changedInstallation(change framehost.InstallationChange) (frame.InstallationID, error) {
	var id frame.InstallationID
	if change.Before != nil {
		id = change.Before.ID
	}
	if change.After != nil {
		if change.Before != nil && id != change.After.ID {
			return "", fmt.Errorf("%w: one change names the installations %s and %s", frame.ErrInvalid, id, change.After.ID)
		}
		id = change.After.ID
	}
	return id, id.Validate()
}

func (s *storeAuthority) applyInstallation(ctx context.Context, tx *transactionAccess, id frame.InstallationID, change framehost.InstallationChange) error {
	if err := writeInstallation(ctx, tx, id, change); err != nil {
		return err
	}
	for _, ownerID := range slices.Sorted(maps.Keys(s.owners)) {
		owner := s.owners[ownerID]
		if owner.projectInstallation == nil {
			continue
		}
		if err := owner.withinSchema(tx, func(grant Executor) error {
			return owner.projectInstallation(ctx, grant, cloneChange(change))
		}); err != nil {
			return err
		}
	}
	return nil
}

func writeInstallation(ctx context.Context, tx Executor, id frame.InstallationID, change framehost.InstallationChange) error {
	const original = ` WHERE id=? AND release=? AND configuration=? AND enabled=?`
	before, after := change.Before, change.After
	var result sql.Result
	var err error
	switch {
	case before == nil:
		result, err = tx.ExecContext(ctx, `INSERT INTO frame_installations(id,release,configuration,enabled) VALUES(?,?,?,?) ON CONFLICT(id) DO NOTHING`,
			id, after.Release, installationBlob(after.Configuration), after.Enabled)
	case after == nil:
		result, err = tx.ExecContext(ctx, `DELETE FROM frame_installations`+original,
			id, before.Release, installationBlob(before.Configuration), before.Enabled)
	default:
		result, err = tx.ExecContext(ctx, `UPDATE frame_installations SET release=?,configuration=?,enabled=?`+original,
			after.Release, installationBlob(after.Configuration), after.Enabled,
			id, before.Release, installationBlob(before.Configuration), before.Enabled)
	}
	if err != nil {
		return err
	}
	changed, err := result.RowsAffected()
	if err == nil && changed != 1 {
		return fmt.Errorf("%w: the database has another state of the installation %s", framehost.ErrStaleBinding, id)
	}
	return err
}

func installationBlob(configuration []byte) []byte {
	if configuration == nil {
		return []byte{}
	}
	return configuration
}

func cloneChange(change framehost.InstallationChange) framehost.InstallationChange {
	projection := framehost.InstallationChange{Intent: change.Intent}
	if change.Before != nil {
		before := change.Before.Clone()
		projection.Before = &before
	}
	if change.After != nil {
		after := change.After.Clone()
		projection.After = &after
	}
	return projection
}

func (s *storeAuthority) Installations(ctx context.Context) (records []framehost.InstallationRecord, err error) {
	err = s.Read(ctx, func(tx Reader) error {
		rows, err := tx.QueryContext(ctx, `SELECT id,release,configuration,enabled FROM frame_installations ORDER BY id`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var record framehost.InstallationRecord
			if err := rows.Scan(&record.ID, &record.Release, &record.Configuration, &record.Enabled); err != nil {
				return err
			}
			if record.ID.Validate() != nil || record.Release.Validate() != nil {
				return fmt.Errorf("sqlite: the stored installation %.64q has no valid ID or release", record.ID)
			}
			records = append(records, record)
		}
		return rows.Err()
	})
	return records, err
}
