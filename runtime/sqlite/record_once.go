package sqlite

import (
	"database/sql"
	"errors"
)

func recordOnce(read func() (same bool, err error), insert func() error) error {
	same, err := read()
	switch {
	case err == nil && same:
		return nil
	case err == nil:
		return ErrConflict
	case !errors.Is(err, sql.ErrNoRows):
		return err
	default:
		return insert()
	}
}
