package sqlite

import (
	"context"
	"database/sql"
	"errors"

	"github.com/Tangerg/frame/sdk/go"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	"github.com/Tangerg/frame/sdk/go/value"
)

// RealmCredential stores only an authentication verifier. It is not release,
// configuration or diagnostic content and is never projected to plugin code.
type RealmCredential struct {
	ID             string
	Epoch          string
	OperationID    string
	ResumeVerifier value.Digest
}

// RegisterRealm reports commit evidence separately from the failure so the
// caller can retain the original admission when the write may have committed.
func (s *storeAuthority) RegisterRealm(ctx context.Context, credential RealmCredential) (framehost.CommitState, error) {
	if !frame.ValidName(credential.ID) || !frame.ValidName(credential.Epoch) || !frame.ValidName(credential.OperationID) || credential.ResumeVerifier.Validate() != nil {
		return framehost.NotCommitted, frame.ErrInvalid
	}
	state := framehost.NotCommitted
	err := s.admission.Admit(ctx, func(ctx context.Context) error {
		var err error
		state, err = s.transact(ctx, writeTransaction, func(tx Executor) error {
			return recordOnce(func() (bool, error) {
				var previous RealmCredential
				err := tx.QueryRowContext(ctx, `SELECT id,epoch,operation_id,resume_verifier FROM frame_realms WHERE (id=? AND epoch=?) OR operation_id=?`, credential.ID, credential.Epoch, credential.OperationID).Scan(&previous.ID, &previous.Epoch, &previous.OperationID, &previous.ResumeVerifier)
				return previous == credential, err
			}, func() error {
				if _, err := tx.ExecContext(ctx, `INSERT INTO frame_realms(id,epoch,operation_id,resume_verifier) VALUES(?,?,?,?)`, credential.ID, credential.Epoch, credential.OperationID, credential.ResumeVerifier); err != nil {
					return err
				}
				return s.checkRealmHistoryCapacity(ctx, tx)
			})
		}, nil)
		return err
	})
	if state == framehost.CommitIndeterminate {
		err = errors.Join(ErrIndeterminate, err)
	}
	return state, err
}

func (s *storeAuthority) RealmCredential(ctx context.Context, id, epoch string) (RealmCredential, error) {
	if !frame.ValidName(id) || !frame.ValidName(epoch) {
		return RealmCredential{}, frame.ErrInvalid
	}
	credential := RealmCredential{ID: id, Epoch: epoch}
	err := s.Read(ctx, func(tx Reader) error {
		return tx.QueryRowContext(ctx, `SELECT operation_id,resume_verifier FROM frame_realms WHERE id=? AND epoch=? AND destroyed=0`, id, epoch).Scan(&credential.OperationID, &credential.ResumeVerifier)
	})
	return credential, err
}

func (s *storeAuthority) RealmOperation(ctx context.Context, operationID string) (RealmCredential, error) {
	if !frame.ValidName(operationID) {
		return RealmCredential{}, frame.ErrInvalid
	}
	credential := RealmCredential{OperationID: operationID}
	var destroyed bool
	err := s.Read(ctx, func(tx Reader) error {
		return tx.QueryRowContext(ctx, `SELECT id,epoch,resume_verifier,destroyed FROM frame_realms WHERE operation_id=?`, operationID).Scan(&credential.ID, &credential.Epoch, &credential.ResumeVerifier, &destroyed)
	})
	if err == nil && destroyed {
		return RealmCredential{}, framehost.ErrFenced
	}
	return credential, err
}

// MarkRealmDestroyed records the trusted host's terminal observation. Only a
// host that owned the original document may supply this evidence.
func (s *storeAuthority) MarkRealmDestroyed(ctx context.Context, id, epoch string) error {
	return s.transaction(ctx, func(tx Executor) error {
		result, err := tx.ExecContext(ctx, `UPDATE frame_realms SET destroyed=1 WHERE id=? AND epoch=?`, id, epoch)
		if err != nil {
			return err
		}
		count, err := result.RowsAffected()
		if err == nil && count == 0 {
			return sql.ErrNoRows
		}
		return err
	})
}
