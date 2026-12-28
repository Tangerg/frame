package sqlite

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"

	framehost "github.com/Tangerg/frame/runtime/host"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

var errProtectionIntegrity = errors.New("sqlite: a stored attempt or Use is damaged")

func corruptProtection(id string, cause error) error {
	if cause == nil {
		return nil
	}
	return fmt.Errorf("%w: %.64q: %w", errProtectionIntegrity, id, cause)
}

type protectedRecord struct {
	id      string
	request []byte
	proof   sql.Null[[]byte]
}

type rowScanner interface{ Scan(...any) error }

type protectionDecoder[T any] func(*protectedRecord, rowScanner) (T, error)

func (r *protectedRecord) scan(row rowScanner, extra ...any) error {
	var digest string
	columns := []any{&r.id, &r.request, &digest, &r.proof}
	if err := row.Scan(append(columns, extra...)...); err != nil {
		return err
	}
	if framevalue.Hash(r.request).String() != digest {
		return corruptProtection(r.id, errors.New("the request does not have its digest"))
	}
	return nil
}

func recordProtection[T any](ctx context.Context, s *storeAuthority, query, id string, request []byte, decode protectionDecoder[T], insert func(Executor) error) (framehost.CommitState, error) {
	if err := s.admitSize("the record of an attempt or a Use", request); err != nil {
		return framehost.NotCommitted, err
	}
	return s.protectionTransaction(ctx, func(tx *transactionAccess) error {
		return recordOnce(func() (bool, error) {
			var row protectedRecord
			if _, err := decode(&row, tx.QueryRowContext(ctx, query, id)); err != nil {
				return false, err
			}
			return bytes.Equal(row.request, request), nil
		}, func() error { return insert(tx) })
	})
}

func settleProtection[T any](ctx context.Context, s *storeAuthority, query, id string, request []byte, decode protectionDecoder[T], settle func(context.Context, Executor) error) error {
	return s.releaseProtection(ctx, func(ctx context.Context, tx Executor) error {
		var row protectedRecord
		_, err := decode(&row, tx.QueryRowContext(ctx, query, id))
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if !bytes.Equal(row.request, request) {
			return ErrConflict
		}
		return settle(ctx, tx)
	})
}

func readRecord[T any](ctx context.Context, store *storeAuthority, query string, decode protectionDecoder[T], id string) (T, error) {
	var result T
	err := store.Read(ctx, func(tx Reader) error {
		var row protectedRecord
		var err error
		result, err = decode(&row, tx.QueryRowContext(ctx, query, id))
		return err
	})
	if err != nil {
		var zero T
		return zero, err
	}
	return result, nil
}

func readRecords[T any](ctx context.Context, store *storeAuthority, query string, decode protectionDecoder[T], args ...any) ([]T, error) {
	var records []T
	err := store.Read(ctx, func(tx Reader) error {
		return visitRecords(ctx, tx, query, decode, func(record T) { records = append(records, record) }, args...)
	})
	if err != nil {
		return nil, err
	}
	return records, nil
}

func visitRecords[T any](ctx context.Context, tx Reader, query string, decode protectionDecoder[T], visit func(T), args ...any) error {
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var row protectedRecord
		record, err := decode(&row, rows)
		if err != nil {
			return err
		}
		visit(record)
	}
	return rows.Err()
}
