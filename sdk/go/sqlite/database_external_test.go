package sqlite_test

import (
	"context"
	"database/sql"

	"github.com/Tangerg/frame/sdk/go/sqlite"
)

type standaloneQuery struct {
	database  sqlite.Database
	ctx       context.Context
	statement string
	args      []any
}

func databaseQuery(database sqlite.Database, ctx context.Context, statement string, args ...any) standaloneQuery {
	return standaloneQuery{database, ctx, statement, args}
}
func (q standaloneQuery) Scan(dest ...any) error {
	return q.database.Read(q.ctx, func(reader sqlite.Reader) error {
		return reader.QueryRowContext(q.ctx, q.statement, q.args...).Scan(dest...)
	})
}
func execDatabase(database sqlite.Database, ctx context.Context, statement string, args ...any) (result sql.Result, err error) {
	err = database.RunInTx(ctx, func(ctx context.Context) error {
		var err error
		result, err = database.Executor(ctx).ExecContext(ctx, statement, args...)
		return err
	})
	return result, err
}
