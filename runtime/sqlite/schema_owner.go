package sqlite

import (
	"context"
	"database/sql"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	framevalue "github.com/Tangerg/frame/sdk/go/value"
	modernc "modernc.org/sqlite"
)

const (
	mainDatabaseName     = "main"
	sqliteMasterName     = "sqlite_master"
	sqliteSchemaName     = "sqlite_schema"
	sqliteSequenceName   = "sqlite_sequence"
	sqliteReservedPrefix = "sqlite_"
)

type schemaWriteSet struct {
	relations map[string]struct{}
}

func (s schemaWriteSet) encode() ([]byte, error) {
	return json.Marshal(slices.Sorted(maps.Keys(s.relations)))
}

func (o Owner) insertSchemaGrant(ctx context.Context, tx Executor) error {
	grant, err := o.schema.encode()
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO frame_owners(id,write_set) VALUES(?,?)`, o.id, grant)
	return err
}

func (s schemaWriteSet) contains(name string) bool {
	_, ok := s.relations[sqliteIdentifier(name)]
	return ok
}

func (s schemaWriteSet) owns(name, database string) bool {
	return sqliteIdentifier(database) == mainDatabaseName && s.contains(name)
}

func (s schemaWriteSet) authorize(action modernc.AuthorizerActionCode, first, second, database, source string) modernc.AuthorizerReturnCode {
	switch action {
	case modernc.AuthInsert, modernc.AuthUpdate, modernc.AuthDelete:
		if s.owns(first, database) {
			return modernc.AuthorizerOK
		}
		return modernc.AuthorizerDeny
	default:
		return readStatements.authorize(action, first, second, database, source)
	}
}

func (schemaWriteSet) rule() string {
	return "an owner can write only to the tables that its own statements created, and cannot control transactions or settings"
}

// SQLite ignores case in identifiers only for ASCII letters.
func sqliteIdentifier(name string) string {
	return strings.Map(func(character rune) rune {
		if character >= 'A' && character <= 'Z' {
			return character + ('a' - 'A')
		}
		return character
	}, name)
}

type schemaAdmission struct {
	existing schemaWriteSet
	writes   schemaWriteSet
	indexes  map[string]struct{}
}

func (a *schemaAdmission) authorize(action modernc.AuthorizerActionCode, first, second, database, source string) modernc.AuthorizerReturnCode {
	if sqliteIdentifier(database) == mainDatabaseName {
		switch action {
		case modernc.AuthCreateTable, modernc.AuthCreateView:
			// A virtual table module can write to other tables.
			return a.admitRelation(first)
		case modernc.AuthCreateIndex, modernc.AuthCreateTrigger:
			if a.writes.contains(second) {
				if action == modernc.AuthCreateIndex {
					a.indexes[sqliteIdentifier(first)] = struct{}{}
				}
				return modernc.AuthorizerOK
			}
		case modernc.AuthReindex:
			if _, ok := a.indexes[sqliteIdentifier(first)]; ok {
				return modernc.AuthorizerOK
			}
		case modernc.AuthInsert, modernc.AuthUpdate, modernc.AuthDelete:
			// CREATE writes SQLite's own catalog. SQLite itself refuses
			// direct writes to it.
			name := sqliteIdentifier(first)
			if name == sqliteMasterName || name == sqliteSchemaName {
				return modernc.AuthorizerOK
			}
		}
	}
	return a.writes.authorize(action, first, second, database, source)
}

func (*schemaAdmission) rule() string {
	return "the statements of an owner can create and change only its own tables, views, indexes and triggers, and no virtual tables"
}

func (a *schemaAdmission) admitRelation(name string) modernc.AuthorizerReturnCode {
	name = sqliteIdentifier(name)
	if name == sqliteSequenceName {
		// SQLite creates this table itself for AUTOINCREMENT.
		return modernc.AuthorizerOK
	}
	if strings.HasPrefix(name, sqliteReservedPrefix) || a.existing.contains(name) {
		return modernc.AuthorizerDeny
	}
	a.writes.relations[name] = struct{}{}
	return modernc.AuthorizerOK
}

func (s *storeAuthority) admitSchema(ctx context.Context, owners []OwnerSchema) (shape framevalue.Digest, err error) {
	database, err := openDatabase(memoryDatabase)
	if err != nil {
		return shape, err
	}
	defer func() { err = errors.Join(err, database.Close()) }()
	connection, err := database.Conn(ctx)
	if err != nil {
		return shape, err
	}
	defer func() { err = errors.Join(err, connection.Close()) }()
	if _, err := connection.ExecContext(ctx, schema); err != nil {
		return shape, err
	}
	existing, err := readSchemaRelations(ctx, connection)
	if err != nil {
		return shape, err
	}
	for _, declaration := range owners {
		admission := &schemaAdmission{existing: existing, writes: schemaWriteSet{relations: make(map[string]struct{})}, indexes: make(map[string]struct{})}
		if err := admitSchemaStatements(ctx, connection, admission, declaration.Statements); err != nil {
			return shape, fmt.Errorf("owner %q: %w", declaration.ID, err)
		}
		owner := s.owners[declaration.ID]
		owner.schema = admission.writes
		s.owners[declaration.ID] = owner
		for name := range admission.writes.relations {
			existing.relations[name] = struct{}{}
		}
	}
	return readSchemaShape(ctx, connection)
}

func admitSchemaStatements(ctx context.Context, connection *sql.Conn, admission *schemaAdmission, statements []string) (err error) {
	defer func() { err = errors.Join(err, registerAuthorizer(connection, nil)) }()
	if err := registerAuthorizer(connection, admission.authorize); err != nil {
		return err
	}
	for index, statement := range statements {
		if _, err := connection.ExecContext(ctx, statement); err != nil {
			return statementError(index, statement, explainRefusal(admission, err))
		}
	}
	return nil
}

func readSchemaRelations(ctx context.Context, connection *sql.Conn) (schemaWriteSet, error) {
	rows, err := connection.QueryContext(ctx, `SELECT name FROM sqlite_master WHERE type IN ('table','view') AND name NOT GLOB 'sqlite_*'`)
	if err != nil {
		return schemaWriteSet{}, err
	}
	defer rows.Close()
	result := schemaWriteSet{relations: make(map[string]struct{})}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return schemaWriteSet{}, err
		}
		result.relations[sqliteIdentifier(name)] = struct{}{}
	}
	return result, rows.Err()
}

func (o Owner) withinSchema(tx *transactionAccess, apply func(Executor) error) error {
	return tx.withPolicy(o.schema, apply)
}
