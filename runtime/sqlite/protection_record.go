package sqlite

import (
	"bytes"
	"context"
	"database/sql"
	"errors"

	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/sdk/go"
	"github.com/Tangerg/frame/sdk/go/value"
)

var errProtectionIntegrity = errors.New("sqlite: invalid stored execution protection")

func corruptProtection(cause error) error {
	if cause == nil {
		return nil
	}
	return errors.Join(errProtectionIntegrity, cause)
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
	if value.Hash(r.request).String() != digest {
		return corruptProtection(errors.New("sqlite: execution protection integrity failure"))
	}
	return nil
}

// recordProtection stores one protection request under its identity. A replay
// of the identical original request confirms it; any other stored request under
// that identity is a conflict, and a corrupt one fences the store.
func recordProtection[T any](ctx context.Context, s *storeAuthority, query, id string, request []byte, decode protectionDecoder[T], insert func(Executor) error) (framehost.CommitState, error) {
	if len(request) > s.maxRequestBytes {
		return framehost.NotCommitted, frame.ErrCapacity
	}
	return s.protectionTransaction(ctx, func(tx Executor) error {
		return recordOnce(func() (bool, error) {
			var row protectedRecord
			if _, err := decode(&row, tx.QueryRowContext(ctx, query, id)); err != nil {
				return false, err
			}
			return bytes.Equal(row.request, request), nil
		}, func() error { return insert(tx) })
	})
}

// settleProtection advances the record of exactly this request. A request that
// never committed protects nothing, which only a write transaction can tell.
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
