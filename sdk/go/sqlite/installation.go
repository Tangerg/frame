package sqlite

import (
	"bytes"
	"context"
	"database/sql"
	json "encoding/json/v2"
	"errors"
	"maps"
	"slices"

	"github.com/Tangerg/frame/sdk/go"
	framehost "github.com/Tangerg/frame/sdk/go/host"
)

func (s *storeAuthority) CommitInstallation(ctx context.Context, change framehost.InstallationChange) (framehost.CommitState, error) {
	if err := s.admission.CheckAdmitted(ctx); err != nil {
		return framehost.NotCommitted, err
	}
	id, err := changedInstallation(change)
	if err != nil {
		return framehost.NotCommitted, err
	}
	state, err := s.transact(ctx, writeTransaction, func(tx Executor) error {
		return s.applyInstallation(ctx, tx, id, change)
	}, s.admission.RequireRecovery)
	if state == framehost.CommitIndeterminate {
		err = errors.Join(ErrIndeterminate, err)
	}
	return state, err
}

func changedInstallation(change framehost.InstallationChange) (framehost.InstallationID, error) {
	var id framehost.InstallationID
	if change.Before != nil {
		id = change.Before.ID
	}
	if change.After != nil {
		if id != "" && id != change.After.ID {
			return "", ErrConflict
		}
		id = change.After.ID
	}
	return id, id.Validate()
}

func (s *storeAuthority) applyInstallation(ctx context.Context, tx Executor, id framehost.InstallationID, change framehost.InstallationChange) error {
	if err := checkInstalled(ctx, tx, id, change.Before); err != nil {
		return err
	}
	if change.After == nil {
		if _, err := tx.ExecContext(ctx, `DELETE FROM frame_installations WHERE id=?`, id); err != nil {
			return err
		}
	} else {
		encoded, err := json.Marshal(change.After)
		if err != nil {
			return err
		}
		if len(encoded) > s.maxRequestBytes {
			return frame.ErrCapacity
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO frame_installations(id,record) VALUES(?,?) ON CONFLICT(id) DO UPDATE SET record=excluded.record`, id, encoded); err != nil {
			return err
		}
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

func checkInstalled(ctx context.Context, tx Executor, id framehost.InstallationID, expected *framehost.InstallationRecord) error {
	var stored []byte
	err := tx.QueryRowContext(ctx, `SELECT record FROM frame_installations WHERE id=?`, id).Scan(&stored)
	switch {
	case expected == nil && err == nil:
		return ErrConflict
	case expected == nil && errors.Is(err, sql.ErrNoRows):
		return nil
	case err != nil:
		return err
	}
	encoded, err := json.Marshal(expected)
	if err != nil {
		return err
	}
	if !bytes.Equal(stored, encoded) {
		return ErrConflict
	}
	return nil
}

func cloneChange(change framehost.InstallationChange) framehost.InstallationChange {
	var projection framehost.InstallationChange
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
		rows, err := tx.QueryContext(ctx, `SELECT id,record FROM frame_installations ORDER BY id`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id framehost.InstallationID
			var data []byte
			if err := rows.Scan(&id, &data); err != nil {
				return err
			}
			var record framehost.InstallationRecord
			if err := json.Unmarshal(data, &record, json.RejectUnknownMembers(true)); err != nil {
				return err
			}
			if record.ID != id || id.Validate() != nil || record.Release.Validate() != nil {
				return errors.New("sqlite: invalid installation record")
			}
			records = append(records, record)
		}
		return rows.Err()
	})
	return records, err
}
