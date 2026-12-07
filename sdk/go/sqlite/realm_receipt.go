package sqlite

import (
	"bytes"
	"context"
	"errors"
	"fmt"

	"github.com/Tangerg/frame/sdk/go"
	"github.com/Tangerg/frame/sdk/go/value"
)

const realmReceiptSchema = `CREATE TABLE frame_realm_receipts (
  operation_id TEXT PRIMARY KEY,
  request_digest TEXT NOT NULL,
  reserved_bytes INTEGER NOT NULL CHECK(reserved_bytes>0),
  receipt BLOB,
  history_bytes INTEGER GENERATED ALWAYS AS (
    length(CAST(operation_id AS BLOB))+length(CAST(request_digest AS BLOB))+CASE WHEN receipt IS NULL THEN reserved_bytes ELSE length(receipt) END
  ) VIRTUAL,
  CHECK(receipt IS NULL OR length(receipt)<=reserved_bytes)
);`

// Only these row transitions write the shared charge. The generated column
// owns the per-row formula, including the reservation-to-receipt transition.
func realmHistoryTriggers(table string) string {
	return fmt.Sprintf(`
CREATE TRIGGER %[1]s_history_insert AFTER INSERT ON %[1]s BEGIN
  UPDATE frame_meta SET realm_history_bytes=realm_history_bytes+NEW.history_bytes WHERE singleton=1;
END;
CREATE TRIGGER %[1]s_history_update AFTER UPDATE ON %[1]s
WHEN OLD.history_bytes<>NEW.history_bytes BEGIN
  UPDATE frame_meta SET realm_history_bytes=realm_history_bytes-OLD.history_bytes+NEW.history_bytes WHERE singleton=1;
END;
CREATE TRIGGER %[1]s_history_delete AFTER DELETE ON %[1]s BEGIN
  UPDATE frame_meta SET realm_history_bytes=realm_history_bytes-OLD.history_bytes WHERE singleton=1;
END;
`, table)
}

var errRealmHistoryIntegrity = errors.New("sqlite: realm history charge differs from its records")

func verifyRealmHistory(ctx context.Context, tx Reader) error {
	var matches bool
	if err := tx.QueryRowContext(ctx, `SELECT realm_history_bytes =
		coalesce((SELECT sum(history_bytes) FROM frame_realms),0) +
		coalesce((SELECT sum(history_bytes) FROM frame_realm_receipts),0)
		FROM frame_meta WHERE singleton=1`).Scan(&matches); err != nil {
		return err
	}
	if !matches {
		return errRealmHistoryIntegrity
	}
	return nil
}

// A reservation admits the largest possible reply before an operation can act.
// The row owns both pending capacity and the eventual reply, so completion never
// competes with another operation for space it was already promised.
type ReceiptReservation struct {
	store        *storeAuthority
	id           string
	request      value.Digest
	maximumBytes int64
}

// A reservation can accompany an error after its transaction body accepted the
// original request. Record must still settle that identity: a missing row proves
// rollback, while an unavailable read leaves acceptance unknown.
func (s *storeAuthority) ReserveRealmReceipt(ctx context.Context, id string, request value.Digest, maximumBytes int64) (*ReceiptReservation, error) {
	if !frame.ValidName(id) || request.Validate() != nil || maximumBytes < 1 {
		return nil, frame.ErrInvalid
	}
	if maximumBytes > s.maxRealmHistoryBytes-int64(len(id)+len(request.String())) {
		return nil, frame.ErrCapacity
	}
	accepted := false
	err := s.transaction(ctx, func(tx Executor) error {
		err := recordOnce(func() (bool, error) {
			var reserved int64
			var original value.Digest
			err := tx.QueryRowContext(ctx, `SELECT request_digest,reserved_bytes FROM frame_realm_receipts WHERE operation_id=?`, id).Scan(&original, &reserved)
			return original == request && reserved == maximumBytes, err
		}, func() error {
			if _, err := tx.ExecContext(ctx, `INSERT INTO frame_realm_receipts(operation_id,request_digest,reserved_bytes) VALUES(?,?,?)`, id, request, maximumBytes); err != nil {
				return err
			}
			return s.checkRealmHistoryCapacity(ctx, tx)
		})
		accepted = err == nil
		return err
	})
	if !accepted {
		return nil, err
	}
	return &ReceiptReservation{store: s, id: id, request: request, maximumBytes: maximumBytes}, err
}

func (s *storeAuthority) checkRealmHistoryCapacity(ctx context.Context, tx Reader) error {
	var used int64
	if err := tx.QueryRowContext(ctx, `SELECT realm_history_bytes FROM frame_meta WHERE singleton=1`).Scan(&used); err != nil {
		return err
	}
	if used > s.maxRealmHistoryBytes {
		return frame.ErrCapacity
	}
	return nil
}

// Reconstruction admits only cleanup for old Realms. Their execution and exit
// evidence remain with their original owners when these epoch-local replies go.
func (s *storeAuthority) RealmReceipt(ctx context.Context, id string) ([]byte, error) {
	if !frame.ValidName(id) {
		return nil, frame.ErrInvalid
	}
	var data []byte
	err := s.Read(ctx, func(tx Reader) error {
		return tx.QueryRowContext(ctx, `SELECT receipt FROM frame_realm_receipts WHERE operation_id=? AND receipt IS NOT NULL`, id).Scan(&data)
	})
	return data, err
}

func (r *ReceiptReservation) Record(ctx context.Context, data []byte) error {
	if r.store == nil || len(data) == 0 {
		return frame.ErrInvalid
	}
	return r.store.transaction(ctx, func(tx Executor) error {
		var prior []byte
		var reserved int64
		var request value.Digest
		if err := tx.QueryRowContext(ctx, `SELECT request_digest,reserved_bytes,receipt FROM frame_realm_receipts WHERE operation_id=?`, r.id).Scan(&request, &reserved, &prior); err != nil {
			return err
		}
		if request != r.request || reserved != r.maximumBytes {
			return ErrConflict
		}
		if prior != nil {
			if !bytes.Equal(data, prior) {
				return ErrConflict
			}
			return nil
		}
		if int64(len(data)) > reserved {
			return frame.ErrCapacity
		}
		_, err := tx.ExecContext(ctx, `UPDATE frame_realm_receipts SET receipt=? WHERE operation_id=?`, data, r.id)
		return err
	})
}
