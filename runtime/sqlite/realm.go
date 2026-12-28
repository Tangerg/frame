package sqlite

import (
	"context"
	"database/sql"
	"fmt"

	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

// RealmCredential identifies a Realm and verifies its resume token, which is
// not stored.
type RealmCredential struct {
	ID             framehost.RealmID
	OperationID    string
	ResumeVerifier framevalue.Digest
}

// RegisterRealm also reports whether the write committed, because a call that
// failed may still have stored the Realm.
func (s *storeAuthority) RegisterRealm(ctx context.Context, credential RealmCredential) (framehost.CommitState, error) {
	if credential.ID.Validate() != nil || !frame.ValidName(credential.OperationID) || credential.ResumeVerifier.Validate() != nil {
		return framehost.NotCommitted, fmt.Errorf("%w: the credential of a Realm needs an ID, an operation ID and a resume verifier", frame.ErrInvalid)
	}
	state := framehost.NotCommitted
	err := s.admission.Admit(ctx, func(ctx context.Context) error {
		var err error
		state, err = s.transact(ctx, writeTransaction, func(tx *transactionAccess) error {
			return recordOnce(func() (bool, error) {
				var previous RealmCredential
				err := tx.QueryRowContext(ctx, `SELECT id,operation_id,resume_verifier FROM frame_realms WHERE id=? OR operation_id=?`, credential.ID, credential.OperationID).Scan(&previous.ID, &previous.OperationID, &previous.ResumeVerifier)
				return previous == credential, err
			}, func() error {
				_, err := tx.ExecContext(ctx, `INSERT INTO frame_realms(id,operation_id,resume_verifier) VALUES(?,?,?)`, credential.ID, credential.OperationID, credential.ResumeVerifier)
				return err
			})
		}, nil)
		return err
	})
	if state == framehost.CommitIndeterminate {
		err = fmt.Errorf("%w: %w", ErrIndeterminate, err)
	}
	return state, err
}

func (s *storeAuthority) RealmCredential(ctx context.Context, id framehost.RealmID) (RealmCredential, error) {
	if err := id.Validate(); err != nil {
		return RealmCredential{}, err
	}
	credential := RealmCredential{ID: id}
	err := s.Read(ctx, func(tx Reader) error {
		return tx.QueryRowContext(ctx, `SELECT operation_id,resume_verifier FROM frame_realms WHERE id=? AND destroyed=0`, id).Scan(&credential.OperationID, &credential.ResumeVerifier)
	})
	return credential, err
}

func (s *storeAuthority) RealmOperation(ctx context.Context, operationID string) (RealmCredential, error) {
	if !frame.ValidName(operationID) {
		return RealmCredential{}, fmt.Errorf("%w: %.64q is not a valid operation ID", frame.ErrInvalid, operationID)
	}
	credential := RealmCredential{OperationID: operationID}
	var destroyed bool
	err := s.Read(ctx, func(tx Reader) error {
		return tx.QueryRowContext(ctx, `SELECT id,resume_verifier,destroyed FROM frame_realms WHERE operation_id=?`, operationID).Scan(&credential.ID, &credential.ResumeVerifier, &destroyed)
	})
	if err == nil && destroyed {
		return RealmCredential{}, fmt.Errorf("%w: the Realm %s is destroyed", framehost.ErrFenced, credential.ID)
	}
	return credential, err
}

// MarkRealmDestroyed records that the document of a Realm is gone, so that this
// is not forgotten if the Host ends before it has settled the exits.
func (s *storeAuthority) MarkRealmDestroyed(ctx context.Context, id framehost.RealmID) error {
	return s.transaction(ctx, func(tx *transactionAccess) error {
		result, err := tx.ExecContext(ctx, `UPDATE frame_realms SET destroyed=1 WHERE id=?`, id)
		if err != nil {
			return err
		}
		count, err := result.RowsAffected()
		if err == nil && count == 0 {
			return fmt.Errorf("sqlite: the Realm %s: %w", id, sql.ErrNoRows)
		}
		return err
	})
}
